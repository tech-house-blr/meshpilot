import base64, json, os, socket, sys, tempfile, threading, unittest

HERE = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, HERE)
_state = tempfile.TemporaryDirectory()
os.environ["MESHPILOT_STATE_DIR"] = _state.name
from werkzeug.security import generate_password_hash  # noqa: E402
json.dump({"secret_key": "test-secret", "password_hash": generate_password_hash("correct horse"),
           "session_idle_seconds": 3600}, open(os.path.join(_state.name, "config.json"), "w"))
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey  # noqa: E402
from meshpilot import app as meshapp, authz, connectors  # noqa: E402
from meshpilot.agentlink import AgentError, agent_for, open_agent, parse_addr, probe, probe_all  # noqa: E402


def fake_agent(reply=b"OK\n", seen=None):
    """A listener that records the first line it receives and answers with `reply`."""
    ln = socket.socket(); ln.bind(("127.0.0.1", 0)); ln.listen(5)

    def run():
        while True:
            try:
                c, _ = ln.accept()
            except OSError:
                return
            line = b""
            while not line.endswith(b"\n"):
                d = c.recv(1)
                if not d:
                    break
                line += d
            if seen is not None:
                seen.append(line)
            c.sendall(reply)
            c.close()
    threading.Thread(target=run, daemon=True).start()
    return ln


class Addr(unittest.TestCase):
    def test_allowed_and_refused_addresses(self):
        for ok in ("127.0.0.1:5901", "100.64.0.5:5901", "100.127.255.1:1", "192.168.1.9:5901", "10.0.0.2:5901", "[::1]:5901", "[fd7a:115c:a1e0::5]:5901"):
            parse_addr(ok)
        for bad in ("", "nohost", "example.com:5901", "169.254.169.254:80", "8.8.8.8:5901", "0.0.0.0:5901", "224.0.0.1:5901",
                    "127.0.0.1:0", "127.0.0.1:70000", "127.0.0.1:abc", "100.128.0.1:5901"):
            with self.assertRaises(AgentError, msg=bad):
                parse_addr(bad)


class OpenAgent(unittest.TestCase):
    def test_sends_the_grant_and_returns_the_socket_on_ok(self):
        seen = []; ln = fake_agent(seen=seen)
        s = open_agent({"addr": "127.0.0.1:%d" % ln.getsockname()[1]}, "MPG1.x.y")
        self.assertEqual(seen, [b"MPAGENT2 MPG1.x.y\n"]); s.close(); ln.close()

    def test_refusal_and_silence_and_closed_port(self):
        for reply, code in ((b"ERR\n", "agent_refused"), (b"", "agent_refused"), (b"JUNKJUNKJUNK\n", "agent_refused")):
            ln = fake_agent(reply=reply)
            with self.assertRaises(AgentError) as cm:
                open_agent({"addr": "127.0.0.1:%d" % ln.getsockname()[1]}, "g")
            self.assertEqual(cm.exception.code, code); ln.close()
        ln = socket.socket(); ln.bind(("127.0.0.1", 0)); port = ln.getsockname()[1]; ln.close()
        with self.assertRaises(AgentError) as cm:
            open_agent({"addr": "127.0.0.1:%d" % port}, "g")
        self.assertEqual(cm.exception.code, "unreachable")


class Gate(unittest.TestCase):
    def setUp(self):
        meshapp.sessions.revoke_all()
        self.orig = meshapp.ACTOR
        code = meshapp.devices.create_code()
        self.n = getattr(Gate, "n", 0) + 1; Gate.n = self.n
        pub = base64.b64encode(bytes([self.n + 50]) * 32).decode()
        self.dev = meshapp.devices.redeem(code, pub, "box", "linux", "100.70.0.%d:5901" % self.n)
        self.set_inventory([])

    def tearDown(self):
        meshapp.ACTOR = self.orig

    def set_inventory(self, items):
        class P(connectors.Provider):
            id = "tailscale"
            def discover(self): return items
        connectors.PROVIDERS[:] = [P()]; connectors.configure(meshapp.STATE); connectors.machines(force=True)

    def obs(self, **kw):
        base = dict(provider="tailscale", source_id="m1", name="box", addresses=["100.70.0.%d" % self.n], owned=True, online=True)
        base.update(kw)
        return connectors.Observation(**base)

    def test_unknown_revoked_and_addressless_devices(self):
        self.assertEqual(meshapp.machine_gate("dev_nope")[:2], ("unknown_device", 404))
        meshapp.devices.revoke(self.dev["id"])
        self.assertEqual(meshapp.machine_gate(self.dev["id"])[:2], ("revoked", 403))
        code = meshapp.devices.create_code()
        d2 = meshapp.devices.redeem(code, base64.b64encode(bytes([200]) * 32).decode(), "x", "linux", "")
        self.assertEqual(meshapp.machine_gate(d2["id"])[:2], ("no_address", 409))

    def test_an_active_device_the_inventory_does_not_know_is_allowed(self):
        self.assertEqual(meshapp.machine_gate(self.dev["id"])[:2], ("ok", 200))

    def test_inventory_rules_apply_when_the_machine_is_known(self):
        for kw, code, status in (({}, "ok", 200), ({"online": False}, "offline", 409), ({"owned": False}, "foreign_machine", 403)):
            self.set_inventory([self.obs(**kw)])
            self.assertEqual(meshapp.machine_gate(self.dev["id"])[:2], (code, status), kw)
        self.set_inventory([self.obs()])
        connectors.inventory.update("tailscale", [], ok=False)           # provider fails: machine goes stale
        self.assertEqual(meshapp.machine_gate(self.dev["id"])[:2], ("stale_inventory", 409))

    def test_connect_button_data_follows_the_same_rules(self):
        devs = meshapp.devices.listing()
        self.assertEqual(agent_for(["100.70.0.%d" % self.n], devs)["id"], self.dev["id"])
        self.assertIsNone(agent_for(["100.70.9.9"], devs))
        self.assertIsNone(agent_for([], devs))
        m = self.obs()
        self.set_inventory([m]); res = connectors.machines()[0][0]
        self.assertEqual(meshapp._agent_link(res, meshapp.devices.listing()), {"agent": self.dev["id"], "can_connect": True})
        self.set_inventory([self.obs(owned=False)]); res = connectors.machines()[0][0]
        self.assertEqual(meshapp._agent_link(res, meshapp.devices.listing())["can_connect"], False)
        meshapp.devices.revoke(self.dev["id"])                              # a revoked agent offers no button at all
        self.assertEqual(meshapp._agent_link(res, meshapp.devices.listing()), {"agent": None, "can_connect": False})

    def test_probe_sees_a_listening_port_and_a_dead_one_without_sending_anything(self):
        import socket
        srv = socket.socket(); srv.bind(("127.0.0.1", 0)); srv.listen(1)
        up = {"id": "a", "active": True, "addr": "127.0.0.1:%d" % srv.getsockname()[1]}
        srv.settimeout(2); 
        self.assertTrue(probe(up))
        c, _ = srv.accept(); c.settimeout(1)
        self.assertEqual(c.recv(10), b"")                       # it closed without sending a byte
        srv.close()
        self.assertFalse(probe(up))                              # nothing listens there any more
        self.assertFalse(probe({"id": "b", "active": True, "addr": "8.8.8.8:5901"}))   # outside the allowed ranges
        dead = {"id": "c", "active": True, "addr": "127.0.0.1:1"}
        self.assertEqual(probe_all([up, dead, {"id": "r", "active": False, "addr": "127.0.0.1:1"}]), {"a": False, "c": False})

    def test_the_route_is_declared_and_controls(self):
        self.assertEqual(meshapp.app.view_functions["machine_ws"]._operation, "machines.connect")
        self.assertEqual(authz.OPERATIONS["machines.connect"][0], "control")
        self.assertFalse(authz.decide_operation(authz.Actor("v", "viewer"), "machines.connect").allowed)

    def test_the_grant_the_server_makes_verifies_against_its_public_key(self):
        g = meshapp.identity.grant(self.dev["id"], "admin")
        h, p, s = g.split("."); pad = lambda x: x + "=" * (-len(x) % 4)
        Ed25519PublicKey.from_public_bytes(meshapp.identity.public_raw).verify(base64.urlsafe_b64decode(pad(s)), b"meshpilot-grant-v1\n" + base64.urlsafe_b64decode(pad(p)))
        self.assertEqual(json.loads(base64.urlsafe_b64decode(pad(p)))["dev"], self.dev["id"])
        self.assertEqual(meshapp._jti(g), json.loads(base64.urlsafe_b64decode(pad(p)))["jti"])
        self.assertIsNone(meshapp._jti("garbage"))


if __name__ == "__main__":
    unittest.main()
