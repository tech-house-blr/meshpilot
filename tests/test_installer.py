import json, os, shutil, subprocess, sys, tempfile, unittest

HERE = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, HERE)
_state = tempfile.TemporaryDirectory()
os.environ["MESHPILOT_STATE_DIR"] = _state.name
json.dump({"secret_key": "test-secret", "password_hash": "x", "session_idle_seconds": 3600},
          open(os.path.join(_state.name, "config.json"), "w"))
from meshpilot import app as meshapp  # noqa: E402

SCRIPT = os.path.join(HERE, "meshpilot", "installer", "install.sh")


class InstallerTest(unittest.TestCase):
    def test_served_without_a_login_and_is_the_file(self):
        r = meshapp.app.test_client().get("/install")
        self.assertEqual(r.status_code, 200)
        self.assertEqual(r.data, open(SCRIPT, "rb").read())
        self.assertIn("no-store", r.headers["Cache-Control"])
        self.assertTrue(r.data.startswith(b"#!/bin/sh"))

    def test_windows_installer_is_served_without_a_login(self):
        r = meshapp.app.test_client().get("/install.ps1")
        self.assertEqual(r.status_code, 200)
        self.assertIn("no-store", r.headers["Cache-Control"])
        text = r.data.decode("ascii")   # Windows PowerShell 5.1 misreads anything else
        self.assertIn("meshpilot-agent-windows-amd64.exe", text)
        self.assertIn("checksum mismatch", text)

    def run_script(self, *args, env=None):
        e = dict(os.environ, **(env or {}))
        return subprocess.run(["sh", SCRIPT, *args], capture_output=True, text=True, env=e)

    def test_needs_server_and_code(self):
        r = self.run_script()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("--server", r.stderr)

    def test_refuses_root_unless_told(self):
        if os.geteuid() != 0:
            self.skipTest("only meaningful as root")
        r = self.run_script("--server", "https://x", "--code", "c", "--addr", "1.2.3.4")
        self.assertIn("not as root", r.stderr)

    def test_a_checksum_mismatch_installs_nothing(self):
        if os.geteuid() == 0:
            self.skipTest("root is refused earlier")
        d = tempfile.mkdtemp(); home = tempfile.mkdtemp()
        arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(os.uname().machine, "amd64")
        name = "meshpilot-agent-linux-" + arch
        open(os.path.join(d, name), "w").write("not really an agent")
        open(os.path.join(d, "SHA256SUMS"), "w").write("0" * 64 + "  " + name + "\n")
        r = self.run_script("--server", "https://x", "--code", "c", "--addr", "1.2.3.4", "--base", "file://" + d,
                            env={"HOME": home, "PATH": os.environ["PATH"], "XDG_BIN_HOME": ""})
        shutil.rmtree(d); 
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("checksum mismatch", r.stderr + r.stdout)
        self.assertFalse(os.path.exists(os.path.join(home, ".local", "bin", "meshpilot-agent")))
        shutil.rmtree(home)


if __name__ == "__main__":
    unittest.main()
