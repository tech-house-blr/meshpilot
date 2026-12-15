"""Connector interfaces. Stable surface for providers and connectors; bump CONNECTOR_API on breaking changes.

Providers report what they saw as Observations. The inventory (inventory.py) reconciles observations from
every provider into Resources, which is what the rest of Mesh Pilot works with. Who owns a resource and
whether it may be controlled are separate questions: ownership is a fact a provider reports, control is a
decision authz.decide() makes per request.
"""
import socket
from dataclasses import dataclass, field, asdict

CONNECTOR_API = 2   # 2: providers return Observations; Machine and its `controllable` flag are gone

KINDS = ("machine",)
STATES = ("online", "offline", "stale", "gone")


@dataclass
class Observation:
    """One provider's view of one thing, at one moment."""
    provider: str
    source_id: str                      # the provider's own identifier
    name: str
    kind: str = "machine"
    os: str = "unknown"
    addresses: list = field(default_factory=list)
    dns: str = ""
    owner: str = ""
    owned: bool = False                 # the provider says it belongs to the signed-in user
    online: bool = False
    is_self: bool = False
    last_seen: str = ""
    tags: list = field(default_factory=list)


@dataclass
class Resource:
    """A canonical thing Mesh Pilot knows about, merged from one or more providers' observations."""
    id: str
    name: str = ""
    kind: str = "machine"
    os: str = "unknown"
    addresses: list = field(default_factory=list)
    dns: str = ""
    owner: str = ""
    owned: bool = False      # every live source says so
    online: bool = False     # any live source says so
    is_self: bool = False
    last_seen: str = ""
    provider: str = ""       # the source the fields above mostly come from
    tags: list = field(default_factory=list)
    state: str = "offline"   # online | offline | stale (its provider is failing) | gone (no provider reports it)
    first_seen: float = 0.0
    gone_since: float = 0.0
    sources: list = field(default_factory=list)   # [{provider, source_id, seen_at, missing, data}]

    def public(self):
        d = asdict(self)
        d.pop("gone_since")
        d["sources"] = [{"provider": s["provider"], "source_id": s["source_id"], "seen_at": s["seen_at"],
                         "missing": s["missing"]} for s in self.sources]
        return d


class Provider:
    """Finds resources. discover() returns Observations and must not raise: return [] and set .error instead.
    A provider that sets .error is treated as unreachable: nothing it previously reported is dropped."""
    id = "base"
    label = "Base"
    error = None

    def discover(self):
        raise NotImplementedError


class Connector:
    """A way to talk to a resource over one protocol."""
    id = "base"
    label = "Base"
    ports = ()               # TCP ports that hint this protocol is available

    def applies(self, resource):
        return True


# Protocols the on-demand probe looks for. Extend by adding connectors, not by editing the probe.
PROBE_PORTS = {"ssh": 22, "rdp": 3389, "vnc": 5900, "adb": 5555}


def tcp_open(host, port, timeout=1.0):
    try:
        with socket.create_connection((host, port), timeout=timeout):
            return True
    except OSError:
        return False
