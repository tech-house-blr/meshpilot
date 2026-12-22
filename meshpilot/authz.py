"""Authorization decisions, kept apart from discovery and from the HTTP layer.

decide() is a pure function: given who is asking, the machine, the operation and (for "use")
the capability, it returns an allow or deny with a stable code and a plain reason. The routes
call it and never re-implement the rules. Rules run in this order and the first denial wins.

Operations:
  view  read the inventory                     (any role)
  scan  check what a machine can do            (admin; owned, online machine)
  use   open a connection through a capability (admin; owned, online machine, usable and fresh capability)
"""
import time
from dataclasses import dataclass

from .connectors.capabilities import USABLE

READ_ONLY_OPS = ("view",)

# Every route that does something declares one of these names. The risk class decides which roles may call
# it: a viewer gets only "read"; an admin gets everything. Operations that act on another machine
# (scope "machine") are additionally checked by decide() with that machine and its capability.
#   read       harmless to look at (dashboard numbers, lists of services and updates)
#   sensitive  reveals data that should stay private (files, logs, accounts, the audit log, sessions)
#   write      changes something and can be undone
#   destructive  deletes, stops or powers off something
#   control    drives a screen or input device
OPERATIONS = {
    "stats.view": ("read", "host"), "history.view": ("read", "host"), "processes.view": ("read", "host"),
    "storage.view": ("read", "host"), "network.view": ("read", "host"), "services.view": ("read", "host"),
    "updates.view": ("read", "host"), "fs.places": ("read", "host"), "desktop.status": ("read", "host"),
    "machines.view": ("read", "machine"),
    "users.view": ("sensitive", "host"), "logs.view": ("sensitive", "host"), "audit.view": ("sensitive", "host"),
    "sessions.view": ("sensitive", "host"), "fs.list": ("sensitive", "host"), "fs.read": ("sensitive", "host"),
    "fs.download": ("sensitive", "host"),
    "devices.view": ("sensitive", "host"), "devices.enrol": ("write", "host"), "devices.revoke": ("destructive", "host"),
    "devices.remove": ("destructive", "host"),
    "devices.update": ("destructive", "host"),
    "updates.run": ("write", "host"), "sessions.revoke": ("write", "host"), "fs.mkdir": ("write", "host"),
    "fs.rename": ("write", "host"), "fs.paste": ("write", "host"), "fs.upload": ("write", "host"),
    "fs.restore": ("write", "host"), "machines.scan": ("write", "machine"),
    "fs.delete": ("destructive", "host"), "processes.kill": ("destructive", "host"),
    "services.control": ("destructive", "host"), "power.control": ("destructive", "host"),
    "desktop.connect": ("control", "host"), "machines.connect": ("control", "machine"),
}
ROLE_ALLOWS = {"viewer": ("read",), "admin": ("read", "sensitive", "write", "destructive", "control")}


@dataclass(frozen=True)
class Actor:
    id: str
    role: str = "admin"   # admin | viewer


@dataclass(frozen=True)
class Decision:
    allowed: bool
    code: str = "ok"
    reason: str = ""
    status: int = 200      # HTTP status to use when denied

    def public(self):
        return {"allowed": self.allowed, "code": self.code, "reason": self.reason}


def _deny(code, reason, status):
    return Decision(False, code, reason, status)


def decide(actor, machine, operation, capability=None, now=None):
    if operation == "view":
        return Decision(True)
    if operation not in ("scan", "use", "connect"):
        return _deny("unknown_operation", "Unknown operation.", 400)
    if actor is None or actor.role not in ("admin",):
        return _deny("role_read_only", "This account can only view.", 403)
    if machine is None:
        return _deny("unknown_machine", "Unknown machine.", 404)
    if machine.state == "gone":
        return _deny("gone", "No provider reports this machine any more.", 404)
    if machine.state == "stale":
        return _deny("stale_inventory", "Its provider cannot be reached, so this machine's status is out of date.", 409)
    if not machine.owned:
        return _deny("foreign_machine", "This machine belongs to another account, so it is view only.", 403)
    if not machine.online:
        return _deny("offline", "This machine is offline.", 409)
    if operation == "use":
        if capability is None or capability.state == "unknown":
            return _deny("not_scanned", "Scan this machine first to see what it supports.", 409)
        if not capability.fresh(now or time.time()):
            return _deny("capability_stale", "The last scan is out of date. Scan again.", 409)
        if capability.state not in USABLE:
            return _deny("capability_" + capability.state, "%s is %s on this machine." % (capability.protocol.upper(), capability.state), 409)
    return Decision(True)


def decide_operation(actor, operation):
    """Role check for a declared operation. Machine rules for scope "machine" operations stay in decide()."""
    if operation not in OPERATIONS:
        return _deny("unknown_operation", "Unknown operation.", 400)
    risk = OPERATIONS[operation][0]
    if actor is None or risk not in ROLE_ALLOWS.get(actor.role, ()):
        return _deny("role_" + risk, "This account is not allowed to do that (%s)." % operation, 403)
    return Decision(True)
