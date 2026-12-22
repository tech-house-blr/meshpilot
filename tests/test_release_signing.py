"""scripts/sign_release.py must produce what agent/update.go accepts."""
import base64, importlib.util, re, unittest
from pathlib import Path

from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("sign_release", ROOT / "scripts/sign_release.py")
sr = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sr)


class SignRelease(unittest.TestCase):
    def test_manifest_and_signature(self):
        key = Ed25519PrivateKey.generate()
        data = sr.manifest("0.8.0", {"b": b"2", "a": b"1"})
        lines = data.decode().splitlines()
        self.assertEqual(lines[0], "version 0.8.0")
        self.assertEqual([l.split()[1] for l in lines[1:]], ["a", "b"])
        key.public_key().verify(base64.b64decode(sr.sign(key, data)), sr.DOMAIN + data)

    def test_domain_matches_the_agent(self):
        go = (ROOT / "agent/update.go").read_text()
        self.assertIn(sr.DOMAIN.decode().replace("\n", "\\n"), go)


if __name__ == "__main__":
    unittest.main()
