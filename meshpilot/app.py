import glob, json, os, platform, re, secrets, subprocess, threading, time
from concurrent.futures import ThreadPoolExecutor
from functools import wraps

import psutil
from . import authz, connectors
from .audit import AuditLog
from .sessions import SessionStore, IDLE_SECONDS, MAX_SECONDS
from .throttle import LoginThrottle
from .devices import DeviceStore, ServerIdentity, CODE_TTL
from .agentlink import AgentError, AgentInfo, agent_for, control, newer, open_agent, parse_addr, probe_all
from flask import Flask, g, jsonify, render_template, send_file, request, session, redirect, url_for, abort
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
                  PERMANENT_SESSION_LIFETIME=SESSION_MAX, MAX_CONTENT_LENGTH=2 * 1024 ** 3)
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
psutil.cpu_percent(percpu=True)
audit = AuditLog(os.path.join(STATE, "audit.log"))

UNIT_RE = re.compile(r"^[A-Za-z0-9:_.@\\-]+\.(service|timer|socket)$")


# ---------- helpers ----------
def read(path):
    try:
        with open(path) as f:
            return f.read().strip()
    except Exception:
        return None


def sh(cmd, timeout=15):
    try:
        return subprocess.check_output(cmd, text=True, timeout=timeout, stderr=subprocess.STDOUT).strip()
    except subprocess.CalledProcessError as e:
        return (e.output or "").strip()
    except Exception:
        return None


def cpu_temp():
    v = read("/sys/class/thermal/thermal_zone0/temp")
    return round(int(v) / 1000, 1) if v else None


def fan():
    for d in glob.glob("/sys/class/hwmon/hwmon*"):
        rpm = read(d + "/fan1_input")
        if rpm is not None:
            return int(rpm)
    return None


def cpu_freq():
    v = read("/sys/devices/system/cpu/cpu0/cpufreq/scaling_cur_freq")
    return int(v) // 1000 if v else None


def disks():
    out = []
    for p in psutil.disk_partitions():
        if p.fstype in ("", "squashfs", "tmpfs"):
            continue
        try:
            u = psutil.disk_usage(p.mountpoint)
        except Exception:
            continue
        out.append(dict(mount=p.mountpoint, dev=p.device, fs=p.fstype,
                        total=u.total, used=u.used, percent=u.percent))
    return out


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
AUDITED_GET = {"/api/fs/download"}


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
    if request.method == "POST" or p in AUDITED_GET or denied_by_policy:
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


# ---------- history sampler (SQLite, 7 day retention) ----------
import sqlite3
DB = os.path.join(STATE, "metrics.db")
RANGES = {"5m": 300, "30m": 1800, "6h": 21600, "24h": 86400, "7d": 604800}
LIVE = {"rx": 0.0, "tx": 0.0}


def db():
    c = sqlite3.connect(DB, timeout=10)
    c.execute("PRAGMA journal_mode=WAL")
    return c


def init_db():
    c = db()
    c.execute("CREATE TABLE IF NOT EXISTS m (t INTEGER PRIMARY KEY, temp REAL, fan REAL, cpu REAL, ram REAL, rx REAL, tx REAL, load REAL, freq REAL)")
    c.commit(); c.close()


def sampler():
    init_db()
    c = db()
    last = psutil.net_io_counters(); lt = time.time(); n = 0
    psutil.cpu_percent()
    while True:
        time.sleep(5)
        now = time.time(); io = psutil.net_io_counters(); dt = max(now - lt, 0.001)
        LIVE["rx"] = (io.bytes_recv - last.bytes_recv) / dt; LIVE["tx"] = (io.bytes_sent - last.bytes_sent) / dt
        last, lt = io, now
        try:
            c.execute("INSERT OR REPLACE INTO m VALUES (?,?,?,?,?,?,?,?,?)", (int(now), cpu_temp(), fan(), psutil.cpu_percent(),
                      psutil.virtual_memory().percent, LIVE["rx"], LIVE["tx"], os.getloadavg()[0], cpu_freq()))
            n += 1
            if n % 6 == 0:
                c.execute("DELETE FROM m WHERE t < ?", (int(now) - 604800 - 60,)) if n % 720 == 0 else None
                c.commit()
        except Exception:
            pass


threading.Thread(target=sampler, daemon=True).start()


@app.route("/api/history")
@api("history.view")
def history():
    rng = request.args.get("range", "30m")
    span = RANGES.get(rng, 1800)
    step = max(5, span // 240)
    since = int(time.time()) - span
    c = db()
    rows = c.execute("SELECT (t/?)*? AS b, AVG(temp), MAX(temp), AVG(fan), AVG(cpu), MAX(cpu), AVG(ram), AVG(rx), AVG(tx), AVG(load), AVG(freq) FROM m WHERE t >= ? GROUP BY b ORDER BY b",
                     (step, step, since)).fetchall()
    c.close()
    keys = ["t", "temp", "temp_max", "fan", "cpu", "cpu_max", "ram", "rx", "tx", "load", "freq"]
    pts = [dict(zip(keys, [round(v, 2) if isinstance(v, float) else v for v in r])) for r in rows]
    return jsonify(range=rng, span=span, step=step, points=pts)


# ---------- dashboard ----------
@app.route("/api/stats")
@api("stats.view")
def stats():
    now = time.time()
    c = psutil.net_io_counters()
    rx, tx = LIVE["rx"], LIVE["tx"]
    vm, sw = psutil.virtual_memory(), psutil.swap_memory()
    return jsonify(
        hostname=platform.node(),
        model=(read("/proc/device-tree/model") or "").strip("\x00"),
        os=sh(["sh", "-c", ". /etc/os-release; echo $PRETTY_NAME"]),
        kernel=platform.release(), arch=platform.machine(),
        uptime=int(now - psutil.boot_time()), time=time.strftime("%a %d %b %Y %H:%M:%S"),
        load=os.getloadavg(), temp=cpu_temp(), fan=fan(), freq=cpu_freq(),
        throttled=sh(["vcgencmd", "get_throttled"]),
        cpu=psutil.cpu_percent(), cores=psutil.cpu_percent(percpu=True),
        ram=dict(total=vm.total, used=vm.total - vm.available, percent=vm.percent),
        swap=dict(total=sw.total, used=sw.used, percent=sw.percent),
        disks=disks(),
        net=dict(rx=rx, tx=tx, rx_total=c.bytes_recv, tx_total=c.bytes_sent),
        nproc=len(psutil.pids()), tz=(sh(["timedatectl", "show", "-p", "Timezone", "--value"]) or "").strip(),
    )


@app.route("/api/processes")
@api("processes.view")
def processes():
    procs = []
    for p in psutil.process_iter(["pid", "ppid", "name", "username", "cpu_percent", "memory_percent", "status", "cmdline"]):
        i = p.info
        procs.append(dict(pid=i["pid"], ppid=i["ppid"], name=i["name"], user=i["username"],
                          cpu=round(i["cpu_percent"] or 0, 1), mem=round(i["memory_percent"] or 0, 1),
                          status=i["status"], cmd=" ".join(i["cmdline"] or [])[:200]))
    procs.sort(key=lambda x: (x["cpu"], x["mem"]), reverse=True)
    return jsonify(procs=procs, total=len(procs))


@app.route("/api/processes/kill", methods=["POST"])
@api("processes.kill")
def kill():
    d = request.get_json(force=True)
    try:
        pid = int(d["pid"])
        if pid == os.getpid() or pid < 2:
            return jsonify(error="refused"), 400
        p = psutil.Process(pid)
        p.kill() if d.get("signal") == "KILL" else p.terminate()
        return jsonify(ok=True)
    except Exception as e:
        return jsonify(error=str(e)), 400


# ---------- storage / network / users ----------
@app.route("/api/storage")
@api("storage.view")
def storage():
    try:
        devs = json.loads(sh(["lsblk", "-J", "-b", "-o", "NAME,SIZE,TYPE,FSTYPE,MOUNTPOINT,MODEL,TRAN,LABEL"]))["blockdevices"]
    except Exception:
        devs = []
    io = {k: v._asdict() for k, v in psutil.disk_io_counters(perdisk=True).items()}
    return jsonify(devices=devs, fs=disks(), io=io)


@app.route("/api/network")
@api("network.view")
def network():
    stats_ = psutil.net_if_stats()
    io = psutil.net_io_counters(pernic=True)
    out = []
    for name, addrs in psutil.net_if_addrs().items():
        st = stats_.get(name)
        out.append(dict(
            name=name, up=bool(st and st.isup), speed=st.speed if st else 0, mtu=st.mtu if st else 0,
            mac=next((a.address for a in addrs if a.family == psutil.AF_LINK), None),
            ipv4=[a.address for a in addrs if a.family.name == "AF_INET"],
            ipv6=[a.address.split("%")[0] for a in addrs if a.family.name == "AF_INET6"],
            rx=io[name].bytes_recv if name in io else 0, tx=io[name].bytes_sent if name in io else 0))
    return jsonify(ifaces=out, dns=sh(["sh", "-c", "grep ^nameserver /etc/resolv.conf | awk '{print $2}'"]),
                   gw=sh(["sh", "-c", "ip route | awk '/default/{print $3\" via \"$5}'"]))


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


# ---------- updates ----------
upd = {"running": False, "action": None, "log": "", "rc": None, "finished": None, "started": None, "total": 0}
upd_lock = threading.Lock()
LOG_CAP = 400_000
APT_ENV = dict(os.environ, DEBIAN_FRONTEND="noninteractive", LC_ALL="C")
_pk_cache = {"key": None, "pk": []}


def _pkgs():
    """Upgradable packages, cached until the dpkg status or the apt lists change."""
    try:
        key = (os.path.getmtime("/var/lib/dpkg/status"), os.path.getmtime("/var/lib/apt/lists"))
    except OSError:
        key = None
    if key is not None and key == _pk_cache["key"]:
        return _pk_cache["pk"]
    out = sh(["apt", "list", "--upgradable"], 30) or ""
    pk = []
    for l in out.splitlines():
        m = re.match(r"^(\S+?)/(\S+) (\S+) (\S+) \[upgradable from: (\S+)\]", l)
        if m:
            pk.append(dict(name=m[1], repo=m[2], new=m[3], arch=m[4], old=m[5]))
    _pk_cache.update(key=key, pk=pk)
    return pk


def run_apt(action):
    cmds = {"refresh": [["sudo", "-n", "apt-get", "update"]],
            "upgrade": [["sudo", "-n", "apt-get", "update"],
                        ["sudo", "-n", "apt-get", "-y", "-o", "Dpkg::Options::=--force-confold", "upgrade"]]}[action]
    rc = 0
    for c in cmds:
        with upd_lock:
            upd["log"] += "$ " + " ".join(c) + "\n"
        try:
            p = subprocess.Popen(c, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, env=APT_ENV)
            for line in p.stdout:
                with upd_lock:
                    upd["log"] += line
                    if len(upd["log"]) > LOG_CAP:
                        upd["log"] = upd["log"][-LOG_CAP:]
            rc = p.wait()
        except OSError as e:
            with upd_lock:
                upd["log"] += "Could not start: %s\n" % e
            rc = 127
        if rc:
            break
    with upd_lock:
        upd.update(running=False, rc=rc, finished=time.strftime("%H:%M:%S"))


def _last_refresh():
    try:
        last = max(os.path.getmtime(p) for p in glob.glob("/var/lib/apt/lists/*Packages*"))
        return time.strftime("%Y-%m-%d %H:%M", time.localtime(last))
    except ValueError:
        return None


@app.route("/api/updates")
@api("updates.view")
def updates_list():
    pk = _pkgs()
    return jsonify(packages=pk, last_refresh=_last_refresh(), reboot_required=os.path.exists("/var/run/reboot-required"))


@app.route("/api/updates/status")
@api("updates.view")
def updates_status():
    """Cheap job poll. The log is returned incrementally from the byte offset 'since'."""
    try:
        since = max(0, int(request.args.get("since", 0)))
    except ValueError:
        since = 0
    with upd_lock:
        st = dict(upd)
    log = st.pop("log")
    if since > len(log):
        since = 0
    return jsonify(job=st, log=log[since:], offset=len(log), last_refresh=_last_refresh(),
                   reboot_required=os.path.exists("/var/run/reboot-required"))


@app.route("/api/updates/run", methods=["POST"])
@api("updates.run")
def updates_run():
    action = (request.get_json(force=True) or {}).get("action")
    if action not in ("refresh", "upgrade"):
        return jsonify(error="bad action"), 400
    total = len(_pkgs()) if action == "upgrade" else 0
    with upd_lock:
        if upd["running"]:
            return jsonify(error="a job is already running"), 409
        upd.update(running=True, action=action, log="", rc=None, finished=None, started=time.time(), total=total)
    threading.Thread(target=run_apt, args=(action,), daemon=True).start()
    return jsonify(ok=True, total=total)


# ---------- services ----------
@app.route("/api/services")
@api("services.view")
def services():
    out = sh(["systemctl", "list-units", "--type=service", "--all", "--no-legend", "--plain", "--no-pager"], 20) or ""
    files = sh(["systemctl", "list-unit-files", "--type=service", "--no-legend", "--plain", "--no-pager"], 20) or ""
    enabled = {l.split()[0]: l.split()[1] for l in files.splitlines() if len(l.split()) > 1}
    res = []
    for l in out.splitlines():
        f = l.split(None, 4)
        if len(f) < 4:
            continue
        res.append(dict(unit=f[0], load=f[1], active=f[2], sub=f[3],
                        desc=f[4] if len(f) > 4 else "", enabled=enabled.get(f[0], "")))
    return jsonify(services=res)


@app.route("/api/services/action", methods=["POST"])
@api("services.control")
def service_action():
    d = request.get_json(force=True)
    unit, act = d.get("unit", ""), d.get("action")
    if not UNIT_RE.match(unit) or act not in ("start", "stop", "restart", "enable", "disable"):
        return jsonify(error="invalid"), 400
    if unit.startswith(("pi-monitor", "meshpilot")) and act in ("stop", "disable"):
        return jsonify(error="refusing to stop the monitor itself"), 400
    return jsonify(ok=True, output=sh(["sudo", "-n", "systemctl", act, unit], 30))


# ---------- logs ----------
@app.route("/api/logs")
@api("logs.view")
def logs():
    n = min(max(int(request.args.get("n", 200)), 10), 2000)
    cmd = ["journalctl", "--no-pager", "-o", "short-iso", "-n", str(n)]
    unit = request.args.get("unit", "")
    if unit:
        if not UNIT_RE.match(unit):
            return jsonify(error="invalid unit"), 400
        cmd += ["-u", unit]
    pr = request.args.get("priority", "")
    if pr in list("01234567"):
        cmd += ["-p", pr]
    if request.args.get("boot") == "1":
        cmd += ["-b"]
    return jsonify(log=sh(cmd, 20) or "")


# ---------- power ----------
@app.route("/api/power", methods=["POST"])
@api("power.control")
def power():
    act = (request.get_json(force=True) or {}).get("action")
    if act not in ("reboot", "poweroff"):
        return jsonify(error="invalid"), 400
    subprocess.Popen(["sh", "-c", f"sleep 2; sudo -n systemctl {act}"])
    return jsonify(ok=True)


# ---------- file browser (runs as the service user, so OS permissions apply) ----------
import mimetypes, pwd, grp, shutil, stat as stmod
IMG = {"image/png", "image/jpeg", "image/gif", "image/webp"}
HOME = os.path.expanduser("~")


def fpath(raw):
    p = (raw or "").strip() or HOME
    if not p.startswith("/") or "\x00" in p:
        abort(400)
    return os.path.normpath(p)


def protected(p):
    """Paths that must never be deleted or renamed."""
    p = os.path.normpath(p)
    if p == "/" or p.count("/") <= 1 or p == HOME or os.path.dirname(p) == "/home":
        return True
    b = os.path.realpath(ROOT); rp = os.path.realpath(p); st = os.path.realpath(STATE)
    return rp == b or b.startswith(rp + "/") or rp.startswith(b + "/venv") or rp == st or rp.startswith(st + "/")


def secret(p):
    return os.path.realpath(p) == os.path.join(os.path.realpath(STATE), "config.json")


def modestr(m):
    return stmod.filemode(m)


def ent(dirp, name):
    fp = os.path.join(dirp, name)
    try:
        st = os.lstat(fp)
    except OSError:
        return None
    t = "link" if stmod.S_ISLNK(st.st_mode) else "dir" if stmod.S_ISDIR(st.st_mode) else "file" if stmod.S_ISREG(st.st_mode) else "other"
    tgt = None; isdir = t == "dir"
    if t == "link":
        try:
            tgt = os.readlink(fp); isdir = os.path.isdir(fp)
        except OSError:
            pass
    try:
        owner = pwd.getpwuid(st.st_uid).pw_name
    except KeyError:
        owner = str(st.st_uid)
    try:
        group = grp.getgrgid(st.st_gid).gr_name
    except KeyError:
        group = str(st.st_gid)
    return dict(name=name, type=t, isdir=isdir, size=st.st_size, mtime=int(st.st_mtime), mode=modestr(st.st_mode), owner=owner, group=group, target=tgt)


@app.route("/api/fs/list")
@api("fs.list")
def fs_list():
    p = fpath(request.args.get("path"))
    if not os.path.isdir(p):
        return jsonify(error="Not a directory"), 404
    try:
        names = os.listdir(p)
    except PermissionError:
        return jsonify(error="Permission denied"), 403
    items = [e for e in (ent(p, n) for n in names) if e]
    try:
        du = shutil.disk_usage(p); disk = dict(total=du.total, free=du.free)
    except OSError:
        disk = None
    return jsonify(path=p, parent=os.path.dirname(p) if p != "/" else None, home=HOME, entries=items, disk=disk)


@app.route("/api/fs/read")
@api("fs.read")
def fs_read():
    p = fpath(request.args.get("path"))
    if not os.path.isfile(p):
        return jsonify(error="Not a file"), 404
    if secret(p):
        return jsonify(error="This file holds the console credentials and cannot be shown"), 403
    size = os.path.getsize(p); lim = 512 * 1024
    try:
        with open(p, "rb") as f:
            data = f.read(lim)
    except OSError as e:
        return jsonify(error=e.strerror or "Cannot read"), 403
    if b"\x00" in data[:8192]:
        return jsonify(binary=True, size=size, mime=mimetypes.guess_type(p)[0])
    return jsonify(text=data.decode("utf-8", "replace"), size=size, truncated=size > lim)


@app.route("/api/fs/download")
@api("fs.download")
def fs_download():
    p = fpath(request.args.get("path"))
    if not os.path.isfile(p) or secret(p):
        abort(404)
    inline = request.args.get("inline") == "1" and (mimetypes.guess_type(p)[0] in IMG)
    r = send_file(p, as_attachment=not inline, download_name=os.path.basename(p), conditional=True)
    r.headers["X-Content-Type-Options"] = "nosniff"
    r.headers["Content-Security-Policy"] = "sandbox; default-src 'none'; img-src 'self'"
    return r


def bad_name(n):
    return (not n) or n in (".", "..") or "/" in n or "\x00" in n or len(n.encode()) > 255


@app.route("/api/fs/mkdir", methods=["POST"])
@api("fs.mkdir")
def fs_mkdir():
    d = request.get_json(silent=True) or {}
    p = fpath(d.get("path")); n = (d.get("name") or "").strip()
    if bad_name(n):
        return jsonify(ok=False, error="Invalid name")
    try:
        os.mkdir(os.path.join(p, n))
    except OSError as e:
        return jsonify(ok=False, error=e.strerror)
    return jsonify(ok=True)


@app.route("/api/fs/rename", methods=["POST"])
@api("fs.rename")
def fs_rename():
    d = request.get_json(silent=True) or {}
    p = fpath(d.get("path")); n = (d.get("name") or "").strip()
    if bad_name(n):
        return jsonify(ok=False, error="Invalid name")
    if protected(p):
        return jsonify(ok=False, error="This path is protected")
    dst = os.path.join(os.path.dirname(p), n)
    if os.path.lexists(dst):
        return jsonify(ok=False, error="A file with that name already exists")
    try:
        os.rename(p, dst)
    except OSError as e:
        return jsonify(ok=False, error=e.strerror)
    return jsonify(ok=True)


TRASH = os.path.join(HOME, ".pi-monitor-trash")
TRASH_DAYS = 7


def purge_trash():
    if not os.path.isdir(TRASH):
        return
    cut = time.time() - TRASH_DAYS * 86400
    for d in os.listdir(TRASH):
        full = os.path.join(TRASH, d)
        try:
            if os.path.getmtime(full) < cut:
                shutil.rmtree(full, ignore_errors=True)
        except OSError:
            pass


@app.route("/api/fs/delete", methods=["POST"])
@api("fs.delete")
def fs_delete():
    d = request.get_json(silent=True) or {}
    p = fpath(d.get("path"))
    if protected(p):
        return jsonify(ok=False, error="This path is protected and cannot be deleted")
    try:
        in_trash = os.path.realpath(p).startswith(os.path.realpath(TRASH) + "/")
        if in_trash or d.get("permanent"):
            if os.path.islink(p) or not os.path.isdir(p):
                os.unlink(p)
            else:
                shutil.rmtree(p)
            return jsonify(ok=True, trashed=False)
        os.makedirs(TRASH, mode=0o700, exist_ok=True)
        purge_trash()
        tid = "%d-%s" % (int(time.time() * 1000), os.urandom(3).hex())
        box = os.path.join(TRASH, tid)
        os.mkdir(box)
        shutil.move(p, os.path.join(box, "item"))
        with open(os.path.join(box, "meta.json"), "w") as f:
            json.dump(dict(orig=p, name=os.path.basename(p)), f)
        os.utime(box)
    except OSError as e:
        return jsonify(ok=False, error=e.strerror)
    return jsonify(ok=True, trashed=True, undo=tid)


@app.route("/api/fs/restore", methods=["POST"])
@api("fs.restore")
def fs_restore():
    d = request.get_json(silent=True) or {}
    tid = str(d.get("id") or "")
    if not re.fullmatch(r"\d+-[0-9a-f]{6}", tid):
        return jsonify(ok=False, error="Invalid item")
    box = os.path.join(TRASH, tid)
    try:
        meta = json.load(open(os.path.join(box, "meta.json")))
    except (OSError, ValueError):
        return jsonify(ok=False, error="Item is no longer in the trash")
    dst = meta["orig"]
    if os.path.lexists(dst):
        return jsonify(ok=False, error="Something with that name now exists at the original location")
    try:
        os.makedirs(os.path.dirname(dst), exist_ok=True)
        shutil.move(os.path.join(box, "item"), dst)
        shutil.rmtree(box, ignore_errors=True)
    except OSError as e:
        return jsonify(ok=False, error=e.strerror)
    return jsonify(ok=True, path=dst)


@app.route("/api/fs/places")
@api("fs.places")
def fs_places():
    out = [dict(name="Home", path=HOME, kind="home"), dict(name="Root", path="/", kind="root")]
    for n, p in (("Logs", "/var/log"), ("Config", "/etc"), ("Temp", "/tmp"), ("Optional software", "/opt"), ("Server data", "/srv")):
        if os.path.isdir(p):
            out.append(dict(name=n, path=p, kind="dir"))
    for part in psutil.disk_partitions():
        mp = part.mountpoint
        if mp == "/" or mp.startswith(("/boot", "/snap")):
            continue
        try:
            u = psutil.disk_usage(mp)
        except OSError:
            continue
        out.append(dict(name=os.path.basename(mp) or mp, path=mp, kind="disk", total=u.total, used=u.used))
    return jsonify(places=out)


def unique_target(dst):
    if not os.path.lexists(dst):
        return dst
    base, ext = os.path.splitext(dst) if not os.path.isdir(dst) else (dst, "")
    n = 1
    while True:
        cand = f"{base} copy{'' if n == 1 else ' ' + str(n)}{ext}"
        if not os.path.lexists(cand):
            return cand
        n += 1


@app.route("/api/fs/paste", methods=["POST"])
@api("fs.paste")
def fs_paste():
    d = request.get_json(silent=True) or {}
    op = d.get("op"); items = d.get("items") or []; dest = fpath(d.get("dest"))
    if op not in ("copy", "move") or not isinstance(items, list) or len(items) > 500 or not os.path.isdir(dest):
        return jsonify(ok=False, error="Invalid request")
    done = 0; errors = []
    for raw in items:
        src = fpath(raw if isinstance(raw, str) else "")
        name = os.path.basename(src)
        if not os.path.lexists(src):
            errors.append(f"{name}: not found"); continue
        rs, rd = os.path.realpath(src), os.path.realpath(dest)
        if os.path.isdir(src) and not os.path.islink(src) and (rd == rs or rd.startswith(rs + "/")):
            errors.append(f"{name}: cannot place a folder inside itself"); continue
        target = os.path.join(dest, name)
        try:
            if op == "move":
                if os.path.dirname(src) == dest:
                    continue
                if protected(src):
                    errors.append(f"{name}: protected"); continue
                if os.path.lexists(target):
                    errors.append(f"{name}: already exists in the destination"); continue
                shutil.move(src, target)
            else:
                target = unique_target(target)
                if os.path.islink(src):
                    os.symlink(os.readlink(src), target)
                elif os.path.isdir(src):
                    shutil.copytree(src, target, symlinks=True)
                else:
                    shutil.copy2(src, target)
            done += 1
        except (OSError, shutil.Error) as e:
            errors.append(f"{name}: {getattr(e, 'strerror', None) or e}")
    return jsonify(ok=not errors, done=done, errors=errors[:5])


@app.route("/api/fs/upload", methods=["POST"])
@api("fs.upload")
def fs_upload():
    p = fpath(request.form.get("path"))
    if not os.path.isdir(p):
        return jsonify(ok=False, error="Destination is not a folder")
    overwrite = request.form.get("overwrite") == "1"; saved = []; skipped = []
    for f in request.files.getlist("files"):
        n = os.path.basename((f.filename or "").replace("\\", "/"))
        if bad_name(n):
            continue
        dst = os.path.join(p, n)
        if os.path.lexists(dst) and not overwrite:
            skipped.append(n); continue
        tmp = dst + ".part"
        try:
            f.save(tmp); os.replace(tmp, dst); saved.append(n)
        except OSError as e:
            try: os.unlink(tmp)
            except OSError: pass
            return jsonify(ok=False, error=e.strerror, saved=saved)
    return jsonify(ok=True, saved=saved, skipped=skipped)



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


# ---------- remote desktop (wayvnc on 127.0.0.1:5900, proxied over an authenticated WebSocket) ----------
import socket
from urllib.parse import urlparse
from flask_sock import Sock
sock = Sock(app)


@app.route("/api/desktop/status")
@api("desktop.status")
def desktop_status():
    try:
        socket.create_connection(("127.0.0.1", 5900), timeout=1).close()
        return jsonify(up=True)
    except OSError:
        return jsonify(up=False)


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


@sock.route("/ws/desktop")
@_ws_operation("desktop.connect")
def desktop_ws(ws):
    origin = request.headers.get("Origin", "")
    if origin and urlparse(origin).netloc != request.host:
        return
    try:
        up = socket.create_connection(("127.0.0.1", 5900), timeout=3)
    except OSError:
        return
    up.settimeout(None)
    g.decision = "ok"
    audit.record("desktop.connect", ip=client_ip(), ctx=_ctx())
    done = threading.Event()

    def pump():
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

    threading.Thread(target=pump, daemon=True).start()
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

