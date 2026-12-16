# Gap analysis

This compares Mesh Pilot as it is today with the target described in the product review brief (a provider-independent, secure management plane for private infrastructure). It records what the code does now, checked against the source, not what the roadmap hopes for.

Status values: `implemented`, `partial`, `missing`, `unsafe`, `unclear`, `not applicable yet`. Evidence points at files in the repository at version 0.5.1.

## Summary

Mesh Pilot started as a single-machine console (Pi Monitor) and still behaves like one: most routes act on the host that runs the server. The multi-machine layer is the Tailscale connector and the Machines page, and it is thin. The largest structural gaps are the missing resource and capability model, the lack of any authorization beyond "signed in", and sessions that cannot be revoked.

## Matrix

| # | Requirement | Status | Evidence | Gap and risk |
|---|---|---|---|---|
| 1 | Discovery separate from authorization | implemented | `meshpilot/connectors/base.py` (`Observation`, `Resource`), `meshpilot/authz.py` | Providers only report facts. Ownership is a fact, control is decided per request by `authz.decide`. The `controllable` flag is removed. |
| 2 | Capability model (state, evidence, expiry) | missing | `meshpilot/connectors/__init__.py` `probe()` returns `{name: bool}` | A TCP connect is the only signal. No distinction between detected, available, authenticated and authorized. Results are not stored or expired. |
| 3 | Canonical resource model | implemented | `meshpilot/connectors/base.py`, `meshpilot/connectors/inventory.py` | `Resource` has a kind, a state, source IDs and first-seen time. Only the `machine` kind exists so far. |
| 4 | More than one discovery provider, with reconciliation | implemented | `meshpilot/connectors/inventory.py`, `tests/test_inventory.py` | Observations from different providers merge on DNS name or address, and ownership takes the strictest reading. Only Tailscale exists as a provider so far. |
| 5 | Provider failures do not corrupt inventory | implemented | `meshpilot/connectors/inventory.py`, `tests/test_inventory.py` | A failing provider keeps its resources, shown as `stale`. A resource missing from a good answer becomes `gone` and is forgotten after 30 days. The inventory is saved atomically with mode 0600. |
| 6 | Server-side authorization for every sensitive operation | implemented | `OPERATIONS` and `decide_operation` in `meshpilot/authz.py`, `api(operation)` in `meshpilot/app.py`, `tests/test_operations.py` | Every route declares an operation and the server checks the role before it runs. A test fails if a route lacks one. There is still only one admin account, so the viewer role is enforced but not yet assignable (see row 7). Per-resource rules for other machines come with the agent in 0.5. |
| 7 | Multiple users, OIDC, MFA | missing | one `password_hash` in `config.json` | Single shared admin password. |
| 8 | Session management and revocation | unsafe | Flask signed cookie, `PERMANENT_SESSION_LIFETIME` 12 hours, `logout` only clears the cookie | A stolen cookie stays valid until it expires and cannot be revoked. `SESSION_COOKIE_SECURE` is not set, and the app is served over both HTTP and HTTPS. |
| 9 | Login throttling | implemented | `meshpilot/throttle.py`, `client_ip()` in `meshpilot/app.py`, `tests/test_operation_records.py` | Counts are kept in `throttle.db`, so a restart does not reset them. Keyed on the real client address, so one attacker cannot lock out everyone behind the proxy. Five failures in five minutes lock that client out, and throttled attempts are audited. |
| 10 | CSRF protection | implemented | `api` decorator requires `X-Requested-With: MeshPilot` on POST, cookie is `SameSite=Strict` | Adequate for the current API. State-changing GET routes would break it, and none exist. |
| 11 | Credential vault: encryption and format | implemented | `meshpilot/credvault.py`, `tests/test_vault.py` | AES-256-GCM, versioned format, migrations, private key file. Tested. |
| 12 | Vault: key management, scoping, rotation | partial | `meshpilot/credvault.py` | No key rotation, no per-resource or per-purpose scoping, no backup guidance. The key sits next to the vault, so a compromised host exposes both. This must be stated in `SECURITY.md`. |
| 13 | Vault is used by the application | missing | no route or connector calls `Vault` | The vault exists but nothing stores or uses credentials yet. |
| 14 | Secrets never in logs or ordinary APIs | implemented | `meshpilot/audit.py` records only whitelisted fields | Good design. Needs a regression test once credentials flow through the app. |
| 15 | Audit log content | implemented | `audit_requests` in `meshpilot/app.py`, `meshpilot/audit.py` | Each entry carries an operation ID, operation name, actor, resource, authorization decision and code, outcome and duration. Policy denials are logged even for reads. Older entries without these fields still verify. |
| 16 | Audit integrity | partial | `meshpilot/audit.py` hash chain and `verify()`, `tests/test_audit.py` | Detects edits, but someone with file access can rewrite and re-chain it. Described as tamper-evident in the docs, which is accurate. No remote forwarding or signed checkpoints. |
| 17 | Operations and jobs with cancellation | partial | `X-Operation-Id` and the audit record | Every request has an operation ID and a recorded duration. Long jobs (power, apt) still have no status endpoint, cancellation or timeout. That needs the agent (0.5). |
| 18 | Approval for destructive actions | missing | `power`, `fs/delete`, `processes/kill` | Single click, no confirmation step in the API. |
| 19 | Protocol logic out of API routes | unsafe | `meshpilot/app.py` holds file, process, service, apt, power and VNC proxy code (about 890 lines) | Everything lives in one module. Hard to test and to apply authorization uniformly. |
| 20 | Remote operations on other machines | missing | all `/api/*` routes except `machines` act on the local host | The console manages only the machine it runs on. The multi-machine goal is not implemented. |
| 21 | Agent identity, enrollment, revocation, signed updates | partial | `meshpilot/devices.py`, `agent/identity.go`, `agent/grant.go`, `tests/test_devices.py` | Enrolment with one-time codes, per-device Ed25519 identity, a pinned server key, revocation and server-signed single-use grants (device-bound, 60 s, at most 120 s accepted) and a server proxy `/ws/machine/<id>` that authorizes, audits and issues them are implemented (`meshpilot/agentlink.py`, `tests/test_machine_proxy.py`). The shared token is gone. Still open: signed updates, device-side policy, and the browser UI does not use the new route yet (next PR). |
| 22 | Agent does not duplicate SSH | not applicable yet | `agent/` serves a screen only | Screen sharing is something SSH does not provide. Scope is fine for now. |
| 23 | Plugin isolation | not applicable yet | none | No plugin system exists. The roadmap's plugin API must follow the isolation rules in the brief. |
| 24 | Threat model | partial | `docs/THREAT_MODEL.md` | First version written, not yet reviewed. |
| 25 | API versioning and contracts | missing | unversioned `/api/*` routes | No version prefix, no documented schema. |
| 26 | Health, backup and recovery | partial | `/api/...` health data, `metrics.db` | Host metrics exist. No backup or restore guidance for `config.json`, `vault.*`, `audit.log` and `metrics.db`. |
| 27 | Automated tests | partial | `tests/` (audit, vault, Tailscale parsing, inventory, routes, operations, throttle) | 100 tests, including route tests for authorization allow and deny and the sign-in throttle. Still missing: tests for the agent beyond its own Go tests, and end-to-end browser tests. |

## Highest-risk items

1. Items 1, 2 and 6: control decisions rest on a Tailscale ownership flag and a port probe. Fixing this is the foundation for everything else.
2. Item 8: sessions that cannot be revoked, and no `Secure` flag on the cookie.
3. Item 9: the throttle can be turned into a lockout of every user when running behind the proxy.
4. Item 21: agent trust model. Enrolment and signed grants are done (0.5.0); signed updates and device-side policy remain.

## Proposed order

1. ~~Resource and capability model, with authorization checks per operation~~ (done in 0.4.0).
2. ~~Session hardening: server-side session store with revocation, `Secure` cookie, throttle keyed correctly~~ (done in 0.4.0).
3. ~~Operation records with IDs, carried through the audit log~~ (done in 0.4.0).
4. Agent enrollment with per-device identity and revocation, then the Linux screen backend.
5. Break `meshpilot/app.py` into modules as each area is touched, not in one large rewrite.
