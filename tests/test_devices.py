import base64, json, os, stat, sys, tempfile, unittest

HERE = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, HERE)
_state = tempfile.TemporaryDirectory()
os.environ["MESHPILOT_STATE_DIR"] = _state.name
from werkzeug.security import generate_password_hash  # noqa: E402
json.dump({"secret_key": "test-secret", "password_hash": generate_password_hash("correct horse"),
           "session_idle_seconds": 3600}, open(os.path.join(_state.name, "config.json"), "w"))
from meshpilot import app as meshapp, authz  # noqa: E402
from meshpilot.devices import DeviceStore, ServerIdentity, CODE_TTL, MAX_OPEN_CODES  # noqa: E402

H = {"X-Requested-With": "MeshPilot"}


def key(n=1):
    return base64.b64encode(bytes([n]) * 32).decode()


class StoreTest(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.s = DeviceStore(os.path.join(self.d.name, "d.db"))

    def tearDown(self):
        self.d.cleanup()

    def test_code_works_once_and_creates_a_device(self):
        c = self.s.create_code(now=100)
        dev = self.s.redeem(c, key(), "lab pi", "linux", "100.1.1.1:5901", ip="100.2.2.2", now=101)
        self.assertRegex(dev["id"], r"^dev_[0-9a-f]{12}$")
        self.assertEqual((dev["name"], dev["os"], dev["active"], dev["enrolled_from"]), ("lab pi", "linux", True, "100.2.2.2"))
        self.assertIsNone(self.s.redeem(c, key(2), "again", "linux", "", now=102))     # spent
        self.assertEqual(len(self.s.listing()), 1)

    def test_code_is_stored_hashed_and_typing_style_does_not_matter(self):
        c = self.s.create_code(now=100)
        self.assertNotIn(c.replace("-", ""), open(self.s.path, "rb").read().decode("latin1"))
        self.assertTrue(self.s.redeem(c.lower().replace("-", " "), key(), "x", "linux", "", now=101))

    def test_expired_wrong_and_malformed_are_refused(self):
        c = self.s.create_code(now=100)
        self.assertIsNone(self.s.redeem(c, key(), "x", "linux", "", now=100 + CODE_TTL + 1))
        c = self.s.create_code(now=100)
        self.assertIsNone(self.s.redeem("AAAA-AAAA-AAAA", key(), "x", "linux", "", now=101))
        self.assertIsNone(self.s.redeem(c, "not base64!!", "x", "linux", "", now=101))
        self.assertIsNone(self.s.redeem(c, base64.b64encode(b"short").decode(), "x", "linux", "", now=101))
        self.assertTrue(self.s.redeem(c, key(), "x", "linux", "", now=101))            # bad tries did not burn it

    def test_same_key_cannot_enrol_twice(self):
        self.s.redeem(self.s.create_code(now=1), key(), "a", "linux", "", now=2)
        self.assertIsNone(self.s.redeem(self.s.create_code(now=3), key(), "b", "linux", "", now=4))

    def test_open_codes_are_limited(self):
        for _ in range(MAX_OPEN_CODES):
            self.assertTrue(self.s.create_code(now=10))
        self.assertIsNone(self.s.create_code(now=11))
        self.assertTrue(self.s.create_code(now=10 + CODE_TTL + 1))

    def test_revoke_keeps_the_record(self):
        dev = self.s.redeem(self.s.create_code(now=1), key(), "a", "linux", "", now=2)
        self.assertTrue(self.s.revoke(dev["id"], now=5))
        self.assertFalse(self.s.revoke(dev["id"], now=6))
        self.assertFalse(self.s.is_active(dev["id"]))
        self.assertEqual(self.s.get(dev["id"])["revoked"], 5)

    def test_names_are_cleaned_and_file_is_private(self):
        dev = self.s.redeem(self.s.create_code(now=1), key(), "<b>evil</b>\n" + "x" * 200, "linux", "", now=2)
        self.assertNotIn("<", dev["name"]); self.assertLessEqual(len(dev["name"]), 64)
        self.assertEqual(stat.S_IMODE(os.stat(self.s.path).st_mode), 0o600)

    def test_server_identity_is_stable_and_private(self):
        p = os.path.join(self.d.name, "id.key")
        a = ServerIdentity(p); b = ServerIdentity(p)
        self.assertEqual(a.public_b64, b.public_b64)
        self.assertEqual(stat.S_IMODE(os.stat(p).st_mode), 0o600)
        self.assertEqual(len(a.public_raw), 32)
        self.assertRegex(a.fingerprint, r"^([0-9a-f]{4}:){3}[0-9a-f]{4}$")


class RouteTest(unittest.TestCase):
    def setUp(self):
        meshapp.sessions.revoke_all()
        meshapp.throttle.clear()
        meshapp.app.view_functions  # noqa
        self.c = meshapp.app.test_client()
        self.c.post("/login", data={"password": "correct horse"})
        self.anon = meshapp.app.test_client()

    def code(self):
        return self.c.post("/api/devices/enrol-code", json={}, headers=H).get_json()["code"]

    def enrol(self, code, k=None, client=None):
        return (client or self.anon).post("/api/agent/enrol", json={"code": code, "pubkey": k or key(7), "name": "lab", "os": "linux", "addr": "100.1.1.1:5901"})

    def test_full_enrolment_listing_and_revoke(self):
        r = self.enrol(self.code(), key(11))
        j = r.get_json()
        self.assertEqual(r.status_code, 200)
        self.assertEqual(j["server_key"], meshapp.identity.public_b64)
        listing = self.c.get("/api/devices").get_json()
        d = next(x for x in listing["devices"] if x["id"] == j["device_id"])
        self.assertNotIn("pubkey", d)
        self.assertEqual((d["name"], d["active"]), ("lab", True))
        self.assertTrue(self.c.post("/api/devices/revoke", json={"id": d["id"]}, headers=H).get_json()["ok"])
        self.assertFalse(next(x for x in self.c.get("/api/devices").get_json()["devices"] if x["id"] == d["id"])["active"])
        self.assertFalse(self.c.post("/api/devices/revoke", json={"id": d["id"]}, headers=H).get_json()["ok"])

    def test_only_a_revoked_device_can_be_removed(self):
        did = self.enrol(self.code(), key(31)).get_json()["device_id"]
        post = lambda p: self.c.post("/api/devices/" + p, json={"id": did}, headers=H).get_json()
        listed = lambda: any(x["id"] == did for x in self.c.get("/api/devices").get_json()["devices"])
        self.assertFalse(post("remove")["ok"])
        self.assertTrue(listed())
        self.assertTrue(post("revoke")["ok"])
        self.assertTrue(post("remove")["ok"])
        self.assertFalse(listed())

    def test_bad_code_is_refused_audited_and_throttled(self):
        for _ in range(5):
            self.assertEqual(self.enrol("AAAA-AAAA-AAAA", key(3)).status_code, 403)
        last = json.loads(open(meshapp.audit.path).read().splitlines()[-1])
        self.assertEqual((last["event"], last["outcome"], last["operation"], last["decision"]), ("agent.enrol", "denied", "agent.enrol", "bad_code"))
        r = self.enrol(self.code(), key(4))                 # even a good code waits while throttled
        self.assertEqual(r.status_code, 429)

    def test_enrolment_is_audited_with_the_device_id(self):
        j = self.enrol(self.code(), key(21)).get_json()
        e = json.loads(open(meshapp.audit.path).read().splitlines()[-1])
        self.assertEqual((e["event"], e["outcome"], e["resource"], e["detail"]["id"]), ("agent.enrol", "ok", j["device_id"], j["device_id"]))
        self.assertNotIn("code", json.dumps(e))

    def test_management_routes_need_a_login_and_the_right_role(self):
        self.assertEqual(self.anon.get("/api/devices").status_code, 401)
        self.assertEqual(self.anon.post("/api/devices/enrol-code", json={}, headers=H).status_code, 401)
        orig = meshapp.ACTOR
        try:
            meshapp.ACTOR = authz.Actor("v", "viewer")
            self.assertEqual(self.c.get("/api/devices").get_json()["code"], "role_sensitive")
            self.assertEqual(self.c.post("/api/devices/enrol-code", json={}, headers=H).get_json()["code"], "role_write")
            self.assertEqual(self.c.post("/api/devices/revoke", json={"id": "x"}, headers=H).get_json()["code"], "role_destructive")
        finally:
            meshapp.ACTOR = orig

    def test_a_forwarded_address_cannot_dodge_the_enrol_throttle(self):
        for i in range(5):
            self.anon.post("/api/agent/enrol", json={"code": "AAAA-AAAA-AAAA", "pubkey": key(5)}, headers={"X-Forwarded-For": "9.9.9.%d, 100.8.8.8" % i},
                           environ_base={"REMOTE_ADDR": "127.0.0.1"})
        r = self.anon.post("/api/agent/enrol", json={"code": "AAAA-AAAA-AAAA", "pubkey": key(5)}, headers={"X-Forwarded-For": "1.2.3.4, 100.8.8.8"},
                           environ_base={"REMOTE_ADDR": "127.0.0.1"})
        self.assertEqual(r.status_code, 429)


if __name__ == "__main__":
    unittest.main()


class GrantTest(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.ident = ServerIdentity(os.path.join(self.d.name, "id.key"))

    def tearDown(self):
        self.d.cleanup()

    def parts(self, g):
        h, p, s = g.split(".")
        pad = lambda x: x + "=" * (-len(x) % 4)
        return h, json.loads(base64.urlsafe_b64decode(pad(p))), base64.urlsafe_b64decode(pad(s)), base64.urlsafe_b64decode(pad(p))

    def test_grant_is_signed_scoped_and_short(self):
        from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey
        h, c, sig, raw = self.parts(self.ident.grant("dev_a", "admin", now=1000))
        self.assertEqual(h, "MPG1")
        self.assertEqual((c["v"], c["dev"], c["sub"], c["aud"], c["iat"], c["exp"]), (1, "dev_a", "admin", "screen", 1000, 1060))
        Ed25519PublicKey.from_public_bytes(self.ident.public_raw).verify(sig, b"meshpilot-grant-v1\n" + raw)   # raises if wrong

    def test_every_grant_has_its_own_id(self):
        ids = {self.parts(self.ident.grant("dev_a", "admin"))[1]["jti"] for _ in range(50)}
        self.assertEqual(len(ids), 50)
