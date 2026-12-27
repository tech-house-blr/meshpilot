import json, os, secrets, threading, time
from concurrent.futures import ThreadPoolExecutor
from functools import wraps

import psutil
from . import authz, connectors
from .audit import AuditLog
from .sessions import SessionStore, IDLE_SECONDS, MAX_SECONDS
from .throttle import LoginThrottle
from .devices import DeviceStore, ServerIdentity, CODE_TTL
from .agentlink import AgentError, AgentInfo, agent_for, control, newer, open_agent, parse_addr, probe_all
from flask import Flask, g, jsonify, render_template, send_file, request, session, redirect, url_for
from flask.sessions import SecureCookieSessionInterface
from werkzeug.security import check_password_hash

BASE = os.path.dirname(os.path.abspath(__file__))   # the package: templates and static live here
ROOT = os.path.dirname(BASE)                        # the project folder
# Runtime state (config, audit log, sessions, metrics) lives in ./data unless MESHPILOT_STATE_DIR says otherwise.
STATE = os.environ.get("MESHPILOT_STATE_DIR", os.path.join(ROOT, "data"))
conf = json.load(open(os.path.join(STATE, "config.json")))

app = Flask(__name__)
app.secret_key = conf["secret_key"]
SESSION_MAX = int(conf.get("session_max_seconds", MAX_SECONDS))
app.config.update(SESSION_COOKIE_SAMESITE="Strict", SESSION_COOKIE_HTTPONLY=True,
                  PERMANENT_SESSION_LIFETIME=SESSION_MAX, MAX_CONTENT_LENGTH=1024 ** 2)
throttle = LoginThrottle(os.path.join(STATE, "throttle.db"))
devices = DeviceStore(os.path.join(STATE, "devices.db"))
identity = ServerIdentity(os.path.join(STATE, "server_identity.key"))
sessions = SessionStore(os.path.join(STATE, "sessions.db"), idle=int(conf.get("session_idle_seconds", IDLE_SECONDS)),
                        maximum=SESSION_MAX)


def client_ip():
    """The real client address. Behind a proxy on this machine (tailscale serve) every request arrives from
    127.0.0.1, so we read the address the proxy appended to X-Forwarded-For. Only the last entry is trusted,
    because anything before it was written by the client."""
    if request.remote_addr in ("127.0.0.1", "::1"):
        fwd = request.headers.get("X-Forwarded-For", "").split(",")[-1].strip()
        if fwd:
            return fwd
    return request.remote_addr


def _https():
    """True when the browser reached us over HTTPS: directly, or through a proxy on this machine (tailscale serve)."""
    if request.is_secure:
        return True
    return request.remote_addr in ("127.0.0.1", "::1") and request.headers.get("X-Forwarded-Proto", "").lower() == "https"


class _Cookies(SecureCookieSessionInterface):
    def get_cookie_secure(self, app):
        return _https()


app.session_interface = _Cookies()


def authed():
    """The one place that decides whether this request has a live login. Checked against the server-side store."""
    if "authed" not in g:
        token = session.get("sid")
        g.authed = sessions.validate(token) is not None
        if token and not g.authed:
            session.clear()
            audit.record("session.rejected", ip=client_ip(), outcome="denied", ctx=_ctx())
    return g.authed
audit = AuditLog(os.path.join(STATE, "audit.log"))

ACTOR = authz.Actor("admin", "admin")   # one admin account today; every check below already takes an actor


def api(operation):
    """Guard an /api route. Every route must name the operation it performs (see authz.OPERATIONS).
    The server checks, in order: signed in (401), the CSRF header on POST (400), and whether the actor's
    role may perform that operation (403). Machine-level rules run inside the route with authz.decide()."""
    if operation not in authz.OPERATIONS:
        raise ValueError("unknown operation %r" % (operation,))

    def deco(f):
        @wraps(f)
        def w(*a, **k):
            if not authed():
                return jsonify(error="auth"), 401
            if request.method == "POST" and request.headers.get("X-Requested-With") != "MeshPilot":
                return jsonify(error="bad request"), 400
            g.operation = operation
            dec = authz.decide_operation(ACTOR, operation)
            g.decision = dec.code
            if not dec.allowed:
                return jsonify(error=dec.reason, code=dec.code), dec.status
            return f(*a, **k)
        w._operation = operation
        return w
    return deco


# ---------- audit ----------
@app.before_request
def begin_operation():
    """Every request gets an operation id and a start time. The id is returned as X-Operation-Id and written to the audit log."""
    g.op_id = "op_" + secrets.token_hex(6)
    g.t0 = time.perf_counter()


def _ctx():
    t0 = g.get("t0")
    return {"op": g.get("op_id"), "operation": g.get("operation"), "actor": ACTOR.id if authed() else None,
            "resource": g.get("resource", "host" if g.get("operation") else None), "decision": g.get("decision"),
            "ms": round((time.perf_counter() - t0) * 1000, 1) if t0 else None}


@app.after_request
def audit_requests(resp):
    p = request.path
    if not p.startswith("/api/"):
        return resp
    resp.headers["X-Operation-Id"] = g.get("op_id", "")
    if not authed():
        return resp
    denied_by_policy = resp.status_code == 403 and g.get("decision", "ok").startswith("role_")
    if request.method == "POST" or denied_by_policy:
        d = request.get_json(silent=True) if request.is_json else None
        src = d if isinstance(d, dict) else {}
        src = {**request.args.to_dict(), **request.form.to_dict(), **src}
        outcome = "ok" if resp.status_code < 400 else ("denied" if resp.status_code in (401, 403) else "error")
        if outcome == "ok" and resp.is_json and not resp.direct_passthrough:
            body = resp.get_json(silent=True)
            if isinstance(body, dict) and (body.get("ok") is False or body.get("error")):
                outcome = "error"
        audit.record(p[5:].strip("/").replace("/", "."), ip=client_ip(), outcome=outcome, ctx=_ctx(), **src)
    return resp


@app.route("/api/sessions")
@api("sessions.view")
def sessions_list():
    return jsonify(sessions=sessions.listing(session.get("sid")), idle=sessions.idle, maximum=sessions.maximum)


@app.route("/api/sessions/revoke", methods=["POST"])
@api("sessions.revoke")
def sessions_revoke():
    ref = str((request.get_json(silent=True) or {}).get("id", ""))
    n = sessions.revoke_ref(ref)
    return jsonify(ok=n > 0, revoked=n, error=None if n else "no such session")


@app.route("/api/sessions/revoke-others", methods=["POST"])
@api("sessions.revoke")
def sessions_revoke_others():
    return jsonify(ok=True, revoked=sessions.revoke_others(session["sid"]))


@app.route("/api/audit")
@api("audit.view")
def audit_view():
    ok, n, bad = audit.verify()
    return jsonify(entries=audit.tail(300), chain=dict(ok=ok, checked=n, broken_at=bad))


# ---------- auth ----------
@app.route("/login", methods=["GET", "POST"])
def login():
    err = None
    if request.method == "POST":
        ip = client_ip()
        wait = throttle.retry_after(ip)
        if wait:
            audit.record("login", ip=ip, outcome="denied", ctx={"decision": "throttled"})
            err = "Too many attempts. Try again in %d minute%s." % ((wait + 59) // 60, "" if wait <= 60 else "s")
        elif check_password_hash(conf["password_hash"], request.form.get("password", "")):
            throttle.reset(ip)
            old = session.get("sid")
            if old:
                sessions.revoke(old)
            session.clear()
            session.permanent = True
            session["sid"] = sessions.create(ip, request.headers.get("User-Agent"))
            audit.record("login", ip=ip)
            return redirect(url_for("index"))
        else:
            throttle.fail(ip)
            audit.record("login", ip=ip, outcome="denied")
            err = "Invalid password."
    return render_template("login.html", err=err)


@app.route("/logout")
def logout():
    if authed():
        audit.record("logout", ip=client_ip())
    if session.get("sid"):
        sessions.revoke(session["sid"])
    session.clear()
    return redirect(url_for("login"))


@app.route("/")
def index():
    if not authed():
        return redirect(url_for("login"))
    return send_file(os.path.join(BASE, "templates", "index.html"), max_age=0)


# ---------- users on the server ----------
@app.route("/api/users")
@api("users.view")
def users():
    allu = []
    for line in open("/etc/passwd"):
        f = line.strip().split(":")
        uid = int(f[2])
        if uid == 0 or 1000 <= uid < 65534:
            allu.append(dict(name=f[0], uid=uid, gid=int(f[3]), home=f[5], shell=f[6]))
    now = [dict(name=u.name, terminal=u.terminal, host=u.host,
                started=time.strftime("%Y-%m-%d %H:%M", time.localtime(u.started))) for u in psutil.users()]
    return jsonify(users=allu, sessions=now)


# ---------- agents: enrolment and device identity ----------
@app.route("/api/devices")
@api("devices.view")
def devices_list():
    devs = devices.listing()
    up = probe_all(devs)
    live = [d for d in devs if up.get(d["id"])]
    with ThreadPoolExecutor(max_workers=8) as ex:
        infos = dict(zip((d["id"] for d in live), ex.map(agent_info.get, live)))
    latest = _release_version()
    out = []
    for d in devs:
        i = infos.get(d["id"], {})
        out.append(dict({k: v for k, v in d.items() if k != "pubkey"}, online=up.get(d["id"], False),
                        version=i.get("version"), update=i.get("update"),
                        screen=i.get("screen"), screen_note=i.get("screen_note"),
                        wifi_warning=i.get("wifi_warning"),
                        can_update=bool(i.get("updatable")) and newer(latest, i.get("version"))))
    return jsonify(devices=out, server_fingerprint=identity.fingerprint, latest_version=latest)


def _ask_agent(dev):
    return control(dev, identity.grant(dev["id"], ACTOR.id, aud="info"))


agent_info = AgentInfo(_ask_agent)


def _release_version():
    """The server's own version, which is what an agent is offered. The agent still checks the signed release."""
    try:
        with open(os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "VERSION")) as f:
            return f.read().strip()
    except OSError:
        return ""


@app.route("/api/devices/update", methods=["POST"])
@api("devices.update")
def devices_update():
    did = str((request.get_json(silent=True) or {}).get("id", ""))
    g.resource = did
    code, status, dev = machine_gate(did)
    if code != "ok":
        g.decision = code
        return jsonify(ok=False, error="This agent cannot be updated now (%s)." % code.replace("_", " ")), status
    try:
        reply = control(dev, identity.grant(did, ACTOR.id, aud="update"))
    except AgentError as e:
        g.decision = e.code
        return jsonify(ok=False, error=e.message), 502
    agent_info.forget(did)
    if reply.get("error"):
        g.decision = "agent_error"
        return jsonify(ok=False, error=str(reply["error"])[:200]), 409
    return jsonify(ok=True)


@app.route("/api/devices/enrol-code", methods=["POST"])
@api("devices.enrol")
def devices_enrol_code():
    code = devices.create_code()
    if not code:
        return jsonify(ok=False, error="Too many unused codes are open. Use or wait out an existing one."), 429
    g.resource = "enrolment-code"
    return jsonify(ok=True, code=code, expires_in=CODE_TTL, server_fingerprint=identity.fingerprint)


@app.route("/api/devices/revoke", methods=["POST"])
@api("devices.revoke")
def devices_revoke():
    did = str((request.get_json(silent=True) or {}).get("id", ""))
    g.resource = did
    ok = devices.revoke(did)
    return jsonify(ok=ok, error=None if ok else "no such active device")


@app.route("/api/devices/remove", methods=["POST"])
@api("devices.remove")
def devices_remove():
    did = str((request.get_json(silent=True) or {}).get("id", ""))
    g.resource = did
    ok = devices.remove(did)
    if ok:
        agent_info.forget(did)
    return jsonify(ok=ok, error=None if ok else "no such revoked device")


@app.route("/api/agent/enrol", methods=["POST"])
def agent_enrol():
    """The one /api route that is open without a login: an agent proves it holds a valid one-time code.
    Wrong codes count against the client's address like wrong passwords do."""
    ip, key = client_ip(), "enrol:" + client_ip()
    g.operation, g.resource = "agent.enrol", "enrolment"
    wait = throttle.retry_after(key)
    if wait:
        g.decision = "throttled"
        audit.record("agent.enrol", ip=ip, outcome="denied", ctx=_ctx())
        return jsonify(ok=False, error="Too many attempts."), 429
    d = request.get_json(silent=True) or {}
    dev = devices.redeem(d.get("code"), d.get("pubkey"), d.get("name"), d.get("os"), d.get("addr"), ip=ip)
    if not dev:
        throttle.fail(key)
        g.decision = "bad_code"
        audit.record("agent.enrol", ip=ip, outcome="denied", ctx=_ctx())
        return jsonify(ok=False, error="That code is not valid."), 403
    throttle.reset(key)
    g.decision, g.resource = "ok", dev["id"]
    audit.record("agent.enrol", ip=ip, ctx=_ctx(), name=dev["name"], id=dev["id"])
    return jsonify(ok=True, device_id=dev["id"], server_key=identity.public_b64, server_fingerprint=identity.fingerprint)


# ---------- connections to agents ----------
from urllib.parse import urlparse
from flask_sock import Sock
sock = Sock(app)


def _ws_operation(operation):
    def deco(f):
        @wraps(f)
        def w(ws, *a, **k):
            g.operation = operation
            dec = authz.decide_operation(ACTOR, operation) if authed() else None
            g.decision = dec.code if dec else "unauthenticated"
            if not dec or not dec.allowed:
                if dec:     # signed-in but not permitted; anonymous probes are not logged, as for /api
                    audit.record(operation, ip=client_ip(), outcome="denied", ctx=_ctx())
                return
            return f(ws, *a, **k)
        w._operation = operation
        return w
    return deco


def _pump(ws, up):
    """Copy bytes both ways between the browser's WebSocket and a TCP socket until either side closes."""
    done = threading.Event()

    def down():
        try:
            while not done.is_set():
                d = up.recv(65536)
                if not d:
                    break
                ws.send(d)
        except Exception:
            pass
        done.set()
        try:
            ws.close()
        except Exception:
            pass

    threading.Thread(target=down, daemon=True).start()
    try:
        while not done.is_set():
            d = ws.receive()
            if d is None:
                break
            up.sendall(d if isinstance(d, bytes) else d.encode())
    except Exception:
        pass
    done.set()
    try:
        up.close()
    except Exception:
        pass


def machine_gate(did):
    """May this actor open a screen on this enrolled agent? Returns (code, status, device). code 'ok' means yes.
    The device must be active, and when the inventory knows the machine (matched by address) the usual machine
    rules apply: not gone, not stale, owned, online."""
    dev = devices.get(did)
    if not dev:
        return "unknown_device", 404, None
    if not dev["active"]:
        return "revoked", 403, dev
    try:
        host, _ = parse_addr(dev["addr"])
    except AgentError as e:
        return e.code, 409, dev
    res = next((r for r in connectors.machines()[0] if host in r.addresses), None)
    if res is not None:
        d = authz.decide(ACTOR, res, "connect")
        if not d.allowed:
            return d.code, d.status, dev
    return "ok", 200, dev


@sock.route("/ws/machine/<did>")
@_ws_operation("machines.connect")
def machine_ws(ws, did):
    """Browser <-> enrolled agent. The server authorizes, signs a one-use grant for this device and person, and
    only then connects; the agent checks the grant against the server key it pinned."""
    g.resource = did
    origin = request.headers.get("Origin", "")
    code, grant, up = "bad_origin", None, None
    if not origin or urlparse(origin).netloc == request.host:
        code, _, dev = machine_gate(did)
        if code == "ok":
            grant = identity.grant(did, ACTOR.id)
            try:
                up = open_agent(dev, grant)
            except AgentError as e:
                code = e.code
    g.decision = code
    if up is None:
        audit.record("machines.connect", ip=client_ip(), outcome="error" if code in ("unreachable", "agent_refused") else "denied", ctx=_ctx())
        return
    devices.touch(did)
    audit.record("machines.connect", ip=client_ip(), ctx=_ctx(), id=did, grant=_jti(grant))
    _pump(ws, up)
    audit.record("machines.disconnect", ip=client_ip(), ctx=_ctx(), id=did)


def _jti(grant):
    import base64
    try:
        p = grant.split(".")[1]
        return json.loads(base64.urlsafe_b64decode(p + "=" * (-len(p) % 4)))["jti"]
    except Exception:
        return None


# ---------- agent installer (public: it is a script anyone could read; the secret is the one-time code) ----------
@app.route("/install")
def agent_installer():
    r = send_file(os.path.join(BASE, "installer", "install.sh"), mimetype="text/plain", max_age=0)
    r.headers["Cache-Control"] = "no-store"
    return r


@app.route("/install.ps1")
def agent_installer_windows():
    r = send_file(os.path.join(BASE, "installer", "install.ps1"), mimetype="text/plain", max_age=0)
    r.headers["Cache-Control"] = "no-store"
    return r


# ---------- installable app (public: no secrets) ----------
@app.route("/manifest.webmanifest")
def manifest():
    return jsonify(
        name="Mesh Pilot", short_name="Mesh Pilot", start_url="/", scope="/", display="standalone",
        background_color="#1c1f24", theme_color="#1c1f24", description="Admin console for your machines.",
        icons=[dict(src="/static/icons/icon-192.png?v=2", sizes="192x192", type="image/png"),
               dict(src="/static/icons/icon-512.png?v=2", sizes="512x512", type="image/png"),
               dict(src="/static/icons/maskable-512.png?v=2", sizes="512x512", type="image/png", purpose="maskable")]
    ), 200, {"Content-Type": "application/manifest+json"}


@app.route("/sw.js")
def service_worker():
    r = send_file(os.path.join(BASE, "static", "sw.js"), mimetype="text/javascript", max_age=0)
    r.headers["Service-Worker-Allowed"] = "/"
    r.headers["Cache-Control"] = "no-cache"
    return r


@app.route("/favicon.ico")
def favicon():
    return send_file(os.path.join(BASE, "static", "favicon.svg"), mimetype="image/svg+xml", max_age=86400)


# ---------- machines (mesh discovery) ----------
connectors.configure(STATE)
def _caps_for(m):
    out = []
    for c in connectors.capabilities.cached(m.id):
        d = c.public()
        d["authorization"] = authz.decide(ACTOR, m, "use", c).public()
        out.append(d)
    return out


@app.route("/api/machines")
@api("machines.view")
def machines_list():
    ms, errs = connectors.machines(force=request.args.get("force") == "1")
    devs = devices.listing()
    return jsonify(machines=[dict(m.public(), capabilities=_caps_for(m), can_scan=authz.decide(ACTOR, m, "scan").allowed,
                                  **_agent_link(m, devs)) for m in ms], errors=errs)


def _agent_link(m, devs):
    """Connect button data: the enrolled agent on this machine, and whether this person may open it now."""
    d = agent_for(m.addresses, devs)
    if not d:
        return {"agent": None, "can_connect": False}
    return {"agent": d["id"], "can_connect": authz.decide(ACTOR, m, "connect").allowed}


@app.route("/api/machines/probe", methods=["POST"])
@api("machines.scan")
def machines_probe():
    m = connectors.find((request.get_json(force=True) or {}).get("id"))
    g.resource = m.id if m else (request.get_json(silent=True) or {}).get("id")
    dec = authz.decide(ACTOR, m, "scan")
    g.decision = dec.code
    if not dec.allowed:
        return jsonify(error=dec.reason, code=dec.code), dec.status
    connectors.probe(m)
    caps = _caps_for(m)
    return jsonify(capabilities=caps)

