import json, os, sys, tempfile, unittest

HERE = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, HERE)
_state = tempfile.TemporaryDirectory()
os.environ["MESHPILOT_STATE_DIR"] = _state.name
from werkzeug.security import generate_password_hash  # noqa: E402
json.dump({"secret_key": "test-secret", "password_hash": generate_password_hash("correct horse"),
           "session_idle_seconds": 3600}, open(os.path.join(_state.name, "config.json"), "w"))
from meshpilot import app as meshapp, authz  # noqa: E402

H = {"X-Requested-With": "MeshPilot"}
# Routes that are public on purpose: the sign-in flow, the page shell and the installable-app files, agent enrolment and the agent installer script.
PUBLIC = {"login", "logout", "index", "manifest", "service_worker", "favicon", "static", "agent_enrol", "agent_installer"}


class EveryRouteDeclaresAnOperation(unittest.TestCase):
    def test_no_route_without_an_operation(self):
        undeclared = []
        for rule in meshapp.app.url_map.iter_rules():
            if rule.endpoint in PUBLIC:
                continue
            op = getattr(meshapp.app.view_functions[rule.endpoint], "_operation", None)
            if op not in authz.OPERATIONS:
                undeclared.append("%s -> %s" % (rule.rule, op))
        self.assertEqual(undeclared, [], "These routes must be wrapped with @api(\"operation\"): %s" % undeclared)

    def test_every_declared_operation_is_used(self):
        used = {getattr(f, "_operation", None) for f in meshapp.app.view_functions.values()}
        self.assertEqual(set(authz.OPERATIONS) - used, set())

    def test_the_only_open_api_route_is_agent_enrolment(self):
        open_api = [r.rule for r in meshapp.app.url_map.iter_rules()
                    if r.rule.startswith("/api/") and getattr(meshapp.app.view_functions[r.endpoint], "_operation", None) is None]
        self.assertEqual(open_api, ["/api/agent/enrol"])

    def test_websocket_route_is_covered(self):
        self.assertEqual(meshapp.app.view_functions["desktop_ws"]._operation, "desktop.connect")

    def test_api_refuses_an_unknown_operation_at_import(self):
        with self.assertRaises(ValueError):
            meshapp.api("nope.never")


class RoleRules(unittest.TestCase):
    ADMIN, VIEWER = authz.Actor("a", "admin"), authz.Actor("v", "viewer")

    def test_viewer_gets_only_read(self):
        for op, (risk, _) in authz.OPERATIONS.items():
            d = authz.decide_operation(self.VIEWER, op)
            self.assertEqual(d.allowed, risk == "read", op)
            if not d.allowed:
                self.assertEqual((d.status, d.code), (403, "role_" + risk))

    def test_admin_gets_everything(self):
        for op in authz.OPERATIONS:
            self.assertTrue(authz.decide_operation(self.ADMIN, op).allowed, op)

    def test_no_actor_and_unknown_role_are_denied(self):
        self.assertFalse(authz.decide_operation(None, "stats.view").allowed)
        self.assertFalse(authz.decide_operation(authz.Actor("x", "guest"), "stats.view").allowed)

    def test_unknown_operation(self):
        self.assertEqual(authz.decide_operation(self.ADMIN, "nope").code, "unknown_operation")


class RouteEnforcement(unittest.TestCase):
    def setUp(self):
        meshapp.sessions.revoke_all()
        meshapp.throttle.clear()
        self.c = meshapp.app.test_client()
        self.c.post("/login", data={"password": "correct horse"})
        self.orig = meshapp.ACTOR

    def tearDown(self):
        meshapp.ACTOR = self.orig

    def test_viewer_can_read_but_not_change_or_see_private_data(self):
        meshapp.ACTOR = authz.Actor("v", "viewer")
        self.assertEqual(self.c.get("/api/stats").status_code, 200)
        r = self.c.get("/api/audit")
        self.assertEqual((r.status_code, r.get_json()["code"]), (403, "role_sensitive"))
        r = self.c.get("/api/fs/list?path=/")
        self.assertEqual((r.status_code, r.get_json()["code"]), (403, "role_sensitive"))
        r = self.c.post("/api/power", json={"action": "reboot"}, headers=H)
        self.assertEqual((r.status_code, r.get_json()["code"]), (403, "role_destructive"))
        r = self.c.post("/api/fs/delete", json={"paths": ["/tmp/x"]}, headers=H)
        self.assertEqual(r.get_json()["code"], "role_destructive")
        r = self.c.post("/api/processes/kill", json={"pid": 1}, headers=H)
        self.assertEqual(r.get_json()["code"], "role_destructive")

    def test_denied_change_is_audited_and_does_nothing(self):
        meshapp.ACTOR = authz.Actor("v", "viewer")
        before = len(open(meshapp.audit.path).read().splitlines()) if os.path.exists(meshapp.audit.path) else 0
        self.c.post("/api/power", json={"action": "reboot"}, headers=H)
        lines = open(meshapp.audit.path).read().splitlines()
        self.assertEqual(len(lines), before + 1)
        e = json.loads(lines[-1])
        self.assertEqual((e["event"], e["outcome"]), ("power", "denied"))

    def test_signed_out_is_still_401_and_csrf_still_400(self):
        anon = meshapp.app.test_client()
        self.assertEqual(anon.get("/api/stats").status_code, 401)
        self.assertEqual(self.c.post("/api/fs/mkdir", json={}).status_code, 400)

    def test_admin_still_reaches_the_route(self):
        self.assertEqual(self.c.get("/api/stats").status_code, 200)
        self.assertEqual(self.c.get("/api/audit").status_code, 200)


if __name__ == "__main__":
    unittest.main()
