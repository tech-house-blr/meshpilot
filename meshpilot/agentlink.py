"""The server's side of a connection to an enrolled agent: pick a safe address, present a signed grant,
and hand back a socket that is ready to carry RFB. The agent verifies the grant (see agent/grant.go)."""
import ipaddress, socket

TAILNET = ipaddress.ip_network("100.64.0.0/10")
TAILNET6 = ipaddress.ip_network("fd7a:115c:a1e0::/48")
PREAMBLE = b"MPAGENT2 "


class AgentError(Exception):
    """code is what goes in the audit log; message is safe to show."""
    def __init__(self, code, message):
        super().__init__(message)
        self.code, self.message = code, message


def parse_addr(addr):
    """host:port with an IP literal. Only loopback, tailnet and private-network addresses are allowed, so an
    enrolled device cannot make the server connect to link-local, metadata or arbitrary internet hosts."""
    if not addr or ":" not in addr:
        raise AgentError("no_address", "This agent has no address on record.")
    host, _, port = addr.rpartition(":")
    try:
        ip, port = ipaddress.ip_address(host.strip("[]")), int(port)
    except ValueError:
        raise AgentError("bad_address", "This agent's address is not an IP address and port.")
    if not 0 < port < 65536 or ip.is_unspecified or ip.is_multicast or ip.is_link_local:
        raise AgentError("bad_address", "This agent's address is not usable.")
    if not (ip.is_loopback or ip in TAILNET or ip in TAILNET6 or ip.is_private):
        raise AgentError("bad_address", "This agent's address is outside the loopback, tailnet and private ranges.")
    return str(ip), port


def open_agent(device, grant, connect_timeout=3, reply_timeout=5):
    host, port = parse_addr(device["addr"])
    try:
        s = socket.create_connection((host, port), timeout=connect_timeout)
    except OSError:
        raise AgentError("unreachable", "The agent did not answer.")
    try:
        s.settimeout(reply_timeout)
        s.sendall(PREAMBLE + grant.encode() + b"\n")
        line = b""
        while not line.endswith(b"\n") and len(line) < 8:
            c = s.recv(1)
            if not c:
                break
            line += c
        if line != b"OK\n":
            raise AgentError("agent_refused", "The agent refused this connection.")
        s.settimeout(None)
        return s
    except AgentError:
        s.close()
        raise
    except OSError:
        s.close()
        raise AgentError("unreachable", "The agent stopped answering.")


def agent_for(machine_addresses, devs):
    """The enrolled, active agent that lives at one of these addresses, or None. The Machines page uses it to
    put a Connect button on the right row; the server still checks everything again when the button is used."""
    wanted = set(machine_addresses or [])
    for d in devs:
        if not d.get("active"):
            continue
        try:
            host, _ = parse_addr(d["addr"])
        except AgentError:
            continue
        if host in wanted:
            return d
    return None


def probe(device, timeout=1.0):
    """Is anything listening at this agent's address right now? Opens the port and closes it without sending
    anything, so it asks nothing of the agent and cannot start a session."""
    try:
        host, port = parse_addr(device["addr"])
        socket.create_connection((host, port), timeout=timeout).close()
        return True
    except (AgentError, OSError):
        return False


def probe_all(devs, timeout=1.0):
    """{device id: online?} for the active devices, probed at the same time so one dead machine costs one timeout."""
    from concurrent.futures import ThreadPoolExecutor
    act = [d for d in devs if d.get("active")]
    if not act:
        return {}
    with ThreadPoolExecutor(max_workers=min(16, len(act))) as ex:
        return dict(zip((d["id"] for d in act), ex.map(lambda d: probe(d, timeout), act)))
