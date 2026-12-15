import json, os, stat, sys, tempfile, unittest

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
from meshpilot.connectors.base import Observation  # noqa: E402
from meshpilot.connectors.inventory import Inventory, GONE_KEEP  # noqa: E402


def obs(provider="tailscale", sid="a", **kw):
    d = dict(name="atlas", dns="atlas.tn.ts.net", addresses=["100.1.1.1"], owned=True, online=True)
    d.update(kw)
    return Observation(provider=provider, source_id=sid, **d)


class InventoryTest(unittest.TestCase):
    def test_new_observation_becomes_resource(self):
        inv = Inventory()
        inv.update("tailscale", [obs()], ok=True, now=1)
        (r,) = inv.resources()
        self.assertEqual((r.id, r.state, r.name, r.provider), ("tailscale:a", "online", "atlas", "tailscale"))

    def test_same_source_updates_in_place(self):
        inv = Inventory()
        inv.update("tailscale", [obs()], ok=True, now=1)
        inv.update("tailscale", [obs(online=False)], ok=True, now=2)
        (r,) = inv.resources()
        self.assertEqual((r.state, r.first_seen), ("offline", 1))

    def test_two_providers_merge_on_dns_or_address(self):
        inv = Inventory()
        inv.update("tailscale", [obs()], ok=True, now=1)
        inv.update("lan", [obs("lan", "x", dns="", addresses=["100.1.1.1", "192.168.1.5"], name="atlas-lan")], ok=True, now=2)
        (r,) = inv.resources()
        self.assertEqual(len(r.sources), 2)
        self.assertEqual(r.name, "atlas")                        # the first provider is the more trusted one
        self.assertEqual(r.addresses, ["100.1.1.1", "192.168.1.5"])

    def test_different_things_do_not_merge(self):
        inv = Inventory()
        inv.update("tailscale", [obs(), obs(sid="b", name="pi", dns="pi.tn.ts.net", addresses=["100.1.1.2"])], ok=True, now=1)
        self.assertEqual(len(inv.resources()), 2)

    def test_ownership_is_the_strictest_reading(self):
        inv = Inventory()
        inv.update("tailscale", [obs()], ok=True, now=1)
        inv.update("lan", [obs("lan", "x", owned=False)], ok=True, now=2)
        self.assertFalse(inv.resources()[0].owned)

    def test_failing_provider_keeps_resources_and_marks_them_stale(self):
        inv = Inventory()
        inv.update("tailscale", [obs()], ok=True, now=1)
        inv.update("tailscale", [], ok=False, now=2)
        (r,) = inv.resources()
        self.assertEqual(r.state, "stale")
        inv.update("tailscale", [obs()], ok=True, now=3)
        self.assertEqual(inv.resources()[0].state, "online")

    def test_missing_from_a_good_answer_is_gone_then_forgotten(self):
        inv = Inventory()
        inv.update("tailscale", [obs()], ok=True, now=1)
        inv.update("tailscale", [], ok=True, now=2)
        self.assertEqual(inv.resources()[0].state, "gone")
        inv.update("tailscale", [], ok=True, now=2 + GONE_KEEP + 1)
        self.assertEqual(inv.resources(), [])

    def test_gone_resource_comes_back(self):
        inv = Inventory()
        inv.update("tailscale", [obs()], ok=True, now=1)
        inv.update("tailscale", [], ok=True, now=2)
        inv.update("tailscale", [obs()], ok=True, now=3)
        self.assertEqual(inv.resources()[0].state, "online")

    def test_one_provider_missing_keeps_the_other(self):
        inv = Inventory()
        inv.update("tailscale", [obs()], ok=True, now=1)
        inv.update("lan", [obs("lan", "x")], ok=True, now=2)
        inv.update("lan", [], ok=True, now=3)
        (r,) = inv.resources()
        self.assertEqual((r.state, r.provider), ("online", "tailscale"))

    def test_saved_and_reloaded_with_private_permissions(self):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, "inventory.json")
            Inventory(p).update("tailscale", [obs()], ok=True, now=1)
            self.assertEqual(stat.S_IMODE(os.stat(p).st_mode), 0o600)
            self.assertEqual(json.load(open(p))["version"], 1)
            (r,) = Inventory(p).resources()
            self.assertEqual((r.id, r.name), ("tailscale:a", "atlas"))
            self.assertEqual(r.state, "online")

    def test_unreadable_file_is_ignored(self):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, "inventory.json")
            open(p, "w").write("{not json")
            self.assertEqual(Inventory(p).resources(), [])


if __name__ == "__main__":
    unittest.main()
