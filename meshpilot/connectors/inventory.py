"""The inventory: reconciles what providers report into canonical resources and keeps them on disk.

Rules
- One resource per real thing. Observations from the same provider keep their own resource per source id.
  Observations from different providers merge when they share a DNS name or an address.
- A provider that fails never removes anything. Its resources are shown as `stale` until it answers again.
- A provider that answers without a resource it reported before marks that source missing. A resource with
  no live source is `gone`, and is forgotten after GONE_KEEP seconds.
- Ownership is the strictest reading: a merged resource is owned only if every live source says so.
- The file carries a format version, is written atomically and is readable by its owner only.
"""
import json
import os
import tempfile
import threading
import time

from .base import Resource

FORMAT = 1
GONE_KEEP = 30 * 24 * 3600


def _key_dns(o):
    return (o.dns or "").lower()


class Inventory:
    def __init__(self, path=None):
        self.path = path
        self._lock = threading.RLock()
        self._items = {}        # id -> Resource
        self._ok = {}           # provider id -> reachable at the last attempt
        self._priority = []     # provider ids, most trusted first
        self._load()

    # ---------- persistence ----------
    def _load(self):
        if not self.path or not os.path.exists(self.path):
            return
        try:
            with open(self.path) as f:
                doc = json.load(f)
            doc = self._migrate(doc)
            for d in doc["resources"]:
                self._items[d["id"]] = Resource(**d)
        except (OSError, ValueError, KeyError, TypeError):
            self._items = {}    # an unreadable file is rebuilt from the next discovery

    @staticmethod
    def _migrate(doc):
        if "resources" not in doc:
            raise KeyError("resources")
        doc.setdefault("version", FORMAT)
        return doc

    def _save(self):
        if not self.path:
            return
        from dataclasses import asdict
        doc = {"version": FORMAT, "resources": [asdict(r) for r in self._items.values()]}
        d = os.path.dirname(self.path) or "."
        fd, tmp = tempfile.mkstemp(dir=d, prefix=".inventory.")
        try:
            with os.fdopen(fd, "w") as f:
                json.dump(doc, f)
            os.chmod(tmp, 0o600)
            os.replace(tmp, self.path)
        except OSError:
            try:
                os.unlink(tmp)
            except OSError:
                pass

    # ---------- reconciliation ----------
    def _find_source(self, provider, source_id):
        for r in self._items.values():
            for s in r.sources:
                if s["provider"] == provider and s["source_id"] == source_id:
                    return r, s
        return None, None

    def _find_match(self, o):
        """A resource from another provider that is the same thing, by DNS name or a shared address."""
        for r in self._items.values():
            if any(s["provider"] == o.provider for s in r.sources):
                continue
            if _key_dns(o) and _key_dns(o) == (r.dns or "").lower():
                return r
            if o.addresses and set(o.addresses) & set(r.addresses):
                return r
        return None

    def update(self, provider, observations, ok, now=None):
        """Fold one provider's discovery result in. ok is False when the provider could not be reached."""
        now = time.time() if now is None else now
        with self._lock:
            self._ok[provider] = bool(ok)
            if provider not in self._priority:
                self._priority.append(provider)
            if ok:
                seen = set()
                for o in observations:
                    seen.add(o.source_id)
                    r, s = self._find_source(provider, o.source_id)
                    data = {k: v for k, v in o.__dict__.items() if k not in ("provider", "source_id")}
                    if s:
                        s.update(seen_at=now, missing=False, data=data)
                    else:
                        r = self._find_match(o)
                        src = {"provider": provider, "source_id": o.source_id, "seen_at": now, "missing": False, "data": data}
                        if r:
                            r.sources.append(src)
                        else:
                            r = Resource(id="%s:%s" % (provider, o.source_id), first_seen=now, sources=[src])
                            self._items[r.id] = r
                    self._derive(r, now)
                for r in self._items.values():
                    for s in r.sources:
                        if s["provider"] == provider and s["source_id"] not in seen and not s["missing"]:
                            s["missing"] = True
                    self._derive(r, now)
                for rid in [i for i, r in self._items.items() if r.gone_since and now - r.gone_since > GONE_KEEP]:
                    del self._items[rid]
            self._save()

    def _derive(self, r, now):
        live = [s for s in r.sources if not s["missing"]]
        if not live:
            if not r.gone_since:
                r.gone_since = now
            r.online = False
            return
        r.gone_since = 0.0
        live.sort(key=lambda s: self._priority.index(s["provider"]) if s["provider"] in self._priority else 99)
        p = live[0]["data"]
        r.provider, r.name, r.kind, r.os, r.dns, r.owner = live[0]["provider"], p["name"], p["kind"], p["os"], p["dns"], p["owner"]
        r.addresses = list(dict.fromkeys(a for s in live for a in s["data"]["addresses"]))
        r.tags = list(dict.fromkeys(t for s in live for t in s["data"]["tags"]))
        r.owned = all(s["data"]["owned"] for s in live)
        r.online = any(s["data"]["online"] for s in live)
        r.is_self = any(s["data"]["is_self"] for s in live)
        r.last_seen = max((s["data"]["last_seen"] for s in live), default="")

    # ---------- reading ----------
    def _state(self, r):
        live = [s for s in r.sources if not s["missing"]]
        if not live:
            return "gone"
        if all(not self._ok.get(s["provider"], True) for s in live):
            return "stale"
        return "online" if r.online else "offline"

    def resources(self):
        with self._lock:
            out = list(self._items.values())
            for r in out:
                r.state = self._state(r)
            out.sort(key=lambda r: (r.state == "gone", not r.is_self, r.state != "online", not r.owned, r.name))
            return out

    def get(self, resource_id):
        return next((r for r in self.resources() if r.id == str(resource_id)), None)
