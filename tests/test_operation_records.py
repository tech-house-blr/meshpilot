import json, os, sys, tempfile, unittest

HERE = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, HERE)
_state = tempfile.TemporaryDirectory()
os.environ["MESHPILOT_STATE_DIR"] = _state.name
from werkzeug.security import generate_password_hash  # noqa: E402
json.dump({"secret_key": "test-secret", "password_hash": generate_password_hash("correct horse"),
           "session_idle_seconds": 3600}, open(os.path.join(_state.name, "config.json"), "w"))
from meshpilot import app as meshapp, authz, connectors  # noqa: E402
from meshpilot.audit import AuditLog  # noqa: E402
from meshpilot.throttle import LoginThrottle  # noqa: E402

H = {"X-Requested-With": "MeshPilot"}


def last_entry():
    return json.loads(open(meshapp.audit.path).read().splitlines()[-1])


class OperationRecords(unittest.TestCase):
    def setUp(self):
        meshapp.sessions.revoke_all()
        meshapp.throttle.clear()
        self.c = meshapp.app.test_client()
        self.c.post("/login", data={"password": "correct horse"})
        self.orig = meshapp.ACTOR

    def tearDown(self):
        meshapp.ACTOR = self.orig

    def test_every_api_response_carries_an_operation_id(self):
        r = self.c.get("/api/stats")
        self.assertRegex(r.headers["X-Operation-Id"], r"^op_[0-9a-f]{12}$")
        self.assertNotEqual(r.headers["X-Operation-Id"], self.c.get("/api/stats").headers["X-Operation-Id"])
        self.assertIn("X-Operation-Id", meshapp.app.test_client().get("/api/stats").headers)   # even when signed out

    def test_a_change_is_recorded_with_who_what_decision_and_time(self):
        r = self.c.post("/api/fs/mkdir", json={"path": "/proc/nope", "name": "x"}, headers=H)
        e = last_entry()
        self.assertEqual(e["op"], r.headers["X-Operation-Id"])
        self.assertEqual((e["operation"], e["actor"], e["resource"], e["decision"]), ("fs.mkdir", "admin", "host", "ok"))
        self.assertIsInstance(e["ms"], float)

    def test_a_policy_denial_is_recorded_even_for_a_read(self):
        meshapp.ACTOR = authz.Actor("v", "viewer")
        r = self.c.get("/api/audit")
        e = last_entry()
        self.assertEqual((r.status_code, e["operation"], e["outcome"], e["decision"], e["actor"]), (403, "audit.view", "denied", "role_sensitive", "v"))

    def test_allowed_reads_are_not_logged(self):
        n = len(open(meshapp.audit.path).read().splitlines())
        self.c.get("/api/stats")
        self.assertEqual(len(open(meshapp.audit.path).read().splitlines()), n)

    def test_scan_records_the_machine_and_the_refusal_code(self):
        class P(connectors.Provider):
            id = "tailscale"
            items = []
            def discover(self): return self.items
        p = P(); connectors.PROVIDERS[:] = [p]; connectors.configure(meshapp.STATE); connectors.inventory._items.clear()
        p.items = [connectors.Observation(provider="tailscale", source_id="z", name="shared", addresses=["100.9.9.9"], owned=False, online=True)]
        r = self.c.post("/api/machines/probe", json={"id": "tailscale:z"}, headers=H)
        e = last_entry()
        self.assertEqual(r.status_code, 403)
        self.assertEqual((e["operation"], e["resource"], e["decision"], e["outcome"]), ("machines.scan", "tailscale:z", "foreign_machine", "denied"))

    def test_chain_verifies_with_old_and_new_entries_mixed(self):
        with tempfile.TemporaryDirectory() as d:
            a = AuditLog(os.path.join(d, "a.log"))
            a.record("login", ip="1.1.1.1")                                   # the 0.3.0 shape
            a.record("fs.delete", ip="1.1.1.1", ctx={"op": "op_x", "operation": "fs.delete", "actor": "admin",
                                                    "resource": "host", "decision": "ok", "ms": 3.2, "junk": "dropped"}, path="/tmp/a")
            a.record("logout", ip="1.1.1.1")
            self.assertEqual(AuditLog(a.path).verify(), (True, 3, None))
            e = json.loads(open(a.path).read().splitlines()[1])
            self.assertNotIn("junk", e)
            self.assertEqual(e["detail"], {"path": "/tmp/a"})
            tampered = open(a.path).read().replace('"decision":"ok"', '"decision":"no"')
            open(a.path, "w").write(tampered)
            self.assertFalse(AuditLog(a.path).verify()[0])


class Throttle(unittest.TestCase):
    def test_locks_after_five_failures_then_releases(self):
        with tempfile.TemporaryDirectory() as d:
            t = LoginThrottle(os.path.join(d, "t.db"))
            for i in range(4):
                t.fail("1.2.3.4", now=1000 + i)
            self.assertEqual(t.retry_after("1.2.3.4", now=1010), 0)
            t.fail("1.2.3.4", now=1004)
            self.assertGreater(t.retry_after("1.2.3.4", now=1010), 0)
            self.assertEqual(t.retry_after("1.2.3.4", now=1000 + 300 + 6), 0)

    def test_one_client_does_not_lock_out_another(self):
        with tempfile.TemporaryDirectory() as d:
            t = LoginThrottle(os.path.join(d, "t.db"))
            for i in range(9):
                t.fail("6.6.6.6", now=1000)
            self.assertGreater(t.retry_after("6.6.6.6", now=1001), 0)
            self.assertEqual(t.retry_after("100.1.1.1", now=1001), 0)

    def test_survives_a_restart_and_private_file(self):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, "t.db")
            t = LoginThrottle(p)
            for i in range(5):
                t.fail("a", now=1000)
            self.assertGreater(LoginThrottle(p).retry_after("a", now=1001), 0)
            self.assertEqual(os.stat(p).st_mode & 0o777, 0o600)

    def test_success_clears_the_count(self):
        with tempfile.TemporaryDirectory() as d:
            t = LoginThrottle(os.path.join(d, "t.db"))
            for i in range(4):
                t.fail("a", now=1000)
            t.reset("a"); t.fail("a", now=1001)
            self.assertEqual(t.retry_after("a", now=1002), 0)


class LoginThrottleRoutes(unittest.TestCase):
    def setUp(self):
        meshapp.throttle.clear()
        self.c = meshapp.app.test_client()

    def attempt(self, ip, pw="wrong"):
        return self.c.post("/login", data={"password": pw}, headers={"X-Forwarded-For": ip}, environ_base={"REMOTE_ADDR": "127.0.0.1"})

    def test_the_proxied_client_address_is_what_gets_throttled(self):
        for _ in range(5):
            self.attempt("100.5.5.5")
        self.assertIn(b"Too many attempts", self.attempt("100.5.5.5").data)
        self.assertEqual(self.attempt("100.7.7.7", "correct horse").status_code, 302)   # someone else still gets in

    def test_a_forged_address_in_front_is_ignored(self):
        for i in range(5):
            self.attempt("9.9.9.%d, 100.5.5.5" % i)
        self.assertIn(b"Too many attempts", self.attempt("1.1.1.1, 100.5.5.5").data)

    def test_forwarded_header_is_ignored_when_not_from_the_proxy(self):
        r = self.c.post("/login", data={"password": "wrong"}, headers={"X-Forwarded-For": "8.8.8.8"}, environ_base={"REMOTE_ADDR": "100.1.1.1"})
        self.assertEqual(json.loads(open(meshapp.audit.path).read().splitlines()[-1])["ip"], "100.1.1.1")


if __name__ == "__main__":
    unittest.main()
