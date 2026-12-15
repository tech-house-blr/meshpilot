"""Mesh Pilot connector layer: providers discover resources, the inventory reconciles them, connectors talk to them."""
import time

from .base import CONNECTOR_API, Observation, Resource, Provider, Connector, PROBE_PORTS, tcp_open
from .inventory import Inventory
from .tailscale import TailscaleProvider
from . import capabilities

PROVIDERS = [TailscaleProvider()]
inventory = Inventory()          # in memory until configure() gives it a file
_cache = {"t": 0, "errors": {}}
TTL = 5


def configure(state_dir):
    """Keep the inventory on disk, so a failing provider does not make known resources disappear."""
    import os
    global inventory
    inventory = Inventory(os.path.join(state_dir, "inventory.json"))
    _cache["t"] = 0


def machines(force=False):
    """Returns (resources, errors). Providers are asked at most every TTL seconds."""
    if force or time.time() - _cache["t"] > TTL:
        errs = {}
        for p in PROVIDERS:
            try:
                found = p.discover()
            except Exception as e:      # providers should not raise; if one does, treat it as unreachable
                found, p.error = [], str(e) or e.__class__.__name__
            if p.error:
                errs[p.id] = p.error
            inventory.update(p.id, found, ok=not p.error)
        _cache.update(t=time.time(), errors=errs)
    return inventory.resources(), _cache["errors"]


def find(resource_id):
    machines()
    return inventory.get(resource_id)


def probe(resource):
    """Scan what a resource supports and remember it. Authorization is checked by the caller (see authz.py)."""
    return capabilities.scan(resource)
