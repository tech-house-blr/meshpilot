import json, socket, threading, unittest

from meshpilot.agentlink import CONTROL, AgentError, AgentInfo, control, newer


def fake_agent(answer):
    srv = socket.socket(); srv.bind(("127.0.0.1", 0)); srv.listen(1)
    got = []

    def serve():
        c, _ = srv.accept()
        got.append(c.recv(4096))
        c.sendall(answer)
        c.close(); srv.close()

    threading.Thread(target=serve, daemon=True).start()
    return {"id": "dev_1", "addr": "127.0.0.1:%d" % srv.getsockname()[1]}, got


class Control(unittest.TestCase):
    def test_reads_the_reply(self):
        dev, got = fake_agent(b"OK\n" + json.dumps({"version": "0.8.0"}).encode() + b"\n")
        self.assertEqual(control(dev, "g")["version"], "0.8.0")
        self.assertEqual(got[0], CONTROL + b"g\n")

    def test_old_agent_refuses(self):
        dev, _ = fake_agent(b"ERR\n")
        with self.assertRaises(AgentError) as e:
            control(dev, "g")
        self.assertEqual(e.exception.code, "agent_refused")

    def test_info_is_cached_and_refusals_longer(self):
        now, calls = [0], []

        def ask(d):
            calls.append(1)
            raise AgentError("agent_refused", "no")

        info = AgentInfo(ask, clock=lambda: now[0])
        dev = {"id": "d"}
        self.assertEqual(info.get(dev), {})
        now[0] = 600
        info.get(dev)
        self.assertEqual(len(calls), 1)

    def test_newer(self):
        self.assertTrue(newer("0.10.0", "0.9.1"))
        for latest, cur in (("0.8.0", "0.8.0"), ("0.7.0", "0.8.0"), ("0.8.0", "dev"), ("0.8.0", None)):
            self.assertFalse(newer(latest, cur))


if __name__ == "__main__":
    unittest.main()
