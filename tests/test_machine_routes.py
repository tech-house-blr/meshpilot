import json, os, sys, tempfile, unittest

HERE = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, HERE)
_state = tempfile.TemporaryDirectory()
os.environ["MESHPILOT_STATE_DIR"] = _state.name
from werkzeug.security import generate_password_hash  # noqa: E402
json.dump({"secret_key": "test-secret", "password_hash": generate_password_hash("correct horse"),
           "session_idle_seconds": 3600}, open(os.path.join(_state.name, "config.json"), "w"))
from meshpilot import app as meshapp, connectors  # noqa: E402   (the first test module to import it decides the state folder)
from meshpilot.connectors.base import Observation, Provider  # noqa: E402

H = {"X-Requested-With": "MeshPilot"}


class Fake(Provider):
    id = "tailscale"
    def __init__(self):
        self.items, self.error = [], None
    def discover(self):
        return self.items


class MachineRouteTest(unittest.TestCase):
    def setUp(self):
        self.p = Fake()
        connectors.PROVIDERS[:] = [self.p]
        connectors.configure(meshapp.STATE)
        connectors.inventory._items.clear()
        meshapp.sessions.revoke_all()
        meshapp.throttle.clear()
        self.c = meshapp.app.test_client()
        self.c.post("/login", data={"password": "correct horse"})

    def obs(self, **kw):
        d = dict(provider="tailscale", source_id="a", name="atlas", addresses=["127.0.0.1"], owned=True, online=True)
        d.update(kw)
        return Observation(**d)

    def list(self):
        return self.c.get("/api/machines?force=1").get_json()

    def test_listing_has_state_and_sources_and_no_controllable_flag(self):
        self.p.items = [self.obs()]
        m = self.list()["machines"][0]
        self.assertEqual((m["state"], m["id"]), ("online", "tailscale:a"))
        self.assertEqual(m["sources"][0]["provider"], "tailscale")
        self.assertNotIn("controllable", m)

    def test_scan_is_offered_only_where_the_server_would_allow_it(self):
        self.p.items = [self.obs(), self.obs(source_id="b", name="shared", addresses=["100.1.1.9"], owned=False),
                        self.obs(source_id="c", name="asleep", addresses=["100.1.1.8"], online=False)]
        got = {m["name"]: m["can_scan"] for m in self.list()["machines"]}
        self.assertEqual(got, {"atlas": True, "shared": False, "asleep": False})

    def test_provider_failure_keeps_the_machine_as_stale_and_blocks_a_scan(self):
        self.p.items = [self.obs()]
        self.list()
        self.p.items, self.p.error = [], "tailscaled socket not found"
        r = self.list()
        self.assertEqual(r["machines"][0]["state"], "stale")
        self.assertIn("tailscale", r["errors"])
        x = self.c.post("/api/machines/probe", json={"id": "tailscale:a"}, headers=H)
        self.assertEqual((x.status_code, x.get_json()["code"]), (409, "stale_inventory"))

    def test_scan_of_a_live_machine_returns_capabilities_without_ports(self):
        self.p.items = [self.obs()]
        r = self.c.post("/api/machines/probe", json={"id": "tailscale:a"}, headers=H)
        self.assertEqual(r.status_code, 200)
        self.assertEqual(set(r.get_json()), {"capabilities"})

    def test_gone_machine_is_404(self):
        self.p.items = [self.obs()]
        self.list()
        self.p.items = []
        self.assertEqual(self.list()["machines"][0]["state"], "gone")
        self.assertEqual(self.c.post("/api/machines/probe", json={"id": "tailscale:a"}, headers=H).status_code, 404)


if __name__ == "__main__":
    unittest.main()
