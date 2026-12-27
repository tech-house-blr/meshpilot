# Changelog

All notable changes are recorded here. The format follows [Keep a Changelog](https://keepachangelog.com) and the project follows [Semantic Versioning](https://semver.org).

## [Unreleased]

## [0.10.0] - 2026-12-28

### Added
- A first Windows agent (64-bit x86): the screen (all monitors as one picture, at real pixels on scaled displays), mouse, keyboard including any Unicode character, and clipboard text from the browser to the machine. H.264 through `ffmpeg` (NVENC, Quick Sync, AMF or x264, whichever works), screenshots otherwise. `install-service` sets it to start when you sign in, without administrator rights. It updates itself from a signed release with rollback, as on Linux. The Machines page shows the PowerShell install command, served from `/install.ps1`. The lock screen, UAC prompts and programs running as administrator cannot be seen or controlled.
- The Windows agent sends the machine's real pointer shape and hotspot (arrow, text cursor, resize handles, hidden), still drawn by the browser so it does not lag.
- Smoother Windows live video: the screen is read with Desktop Duplication (GDI where Windows refuses it), a desktop wider than 4096 pixels is encoded on the graphics card as side-by-side strips, only changed strips are sent, and the next picture is captured while the last is encoded.

### Changed
- Each H.264 picture is sent as soon as the encoder finishes it, without the 10 ms wait that used to mark its end.
- `install-service` now installs `ffmpeg` when it is missing (winget on Windows; apt, dnf, pacman or zypper through `sudo` on Linux), and on KDE the missing live video packages. Without a terminal for `sudo` it prints the command instead, and a failed install does not fail setup. `--no-ffmpeg` (`-NoFFmpeg` for the Windows installer) skips all of it. Self-update never installs anything.

## [0.9.0] - 2026-12-27

### Changed

- **Breaking:** Mesh Pilot is now only about your machines. The Dashboard, Processes, Services, Updates, Logs, Storage, Files, Network, Power and server Desktop pages, which only worked on the machine running the server, are removed along with their API routes. A new Overview page replaces the Dashboard. To see the server's own screen, run the agent on it.

## [0.8.1] - 2026-12-24

### Added
- The Machines page warns when a Linux agent is on Wi-Fi with power saving on, which makes its screen stutter.
- The Machines page shows whether each agent sends live video or screenshots, and when it is screenshots, why. On KDE with missing packages, the page and `install-service` give the command that installs them. Nothing is installed automatically.
- A Remove button on revoked entries in the Machines page. It deletes the entry from the list; the audit log keeps its history. Active agents must be revoked first.

## [0.8.0] - 2026-12-22

### Added
- Agent self-update with rollback. An agent updates on request (the new Update button on the Machines page, or `meshpilot-agent update`) from a release signed with the project's key. If the new version does not start and become ready, the previous one is put back and the page says why. The Machines page also shows each agent's version. Agents from 0.7.1 and earlier need one reinstall to get this: run `meshpilot-agent uninstall`, revoke it on the Machines page and install again. Linux only.

## [0.7.1] - 2026-12-16

### Fixed
- In live video mode on KDE the pointer's shape now follows the remote machine (link hand, text bar, resize arrows, busy). KDE paints the real pointer into the video and the browser no longer draws a second, fixed arrow. The pointer therefore moves with the video rather than instantly. Screenshot mode and X11 still draw the fixed arrow in the browser.

### Fixed
- On a desktop the agent cannot serve (for example GNOME on Wayland), the service now stops with a clear message instead of restarting every five seconds. Run `install-service` again to pick up the change.

## [0.7.0] - 2026-12-16

### Added
- On KDE Plasma, the screen now comes from KDE's own screen-cast feed instead of repeated screenshots. It runs at the screen's frame rate (about 50 fps in testing, against 11 to 14), is encoded as H.264 on the GPU where possible, and is pushed to the browser as it arrives. It shows no consent dialog and shares the whole screen. It needs Python 3 with GStreamer (PipeWire, H.264 encoder plugins) on the machine; without it the agent keeps the previous mode. Re-run `install-service` once so KDE trusts the agent for screen casting.

## [0.6.0] - 2026-12-16

### Added
- The remote screen is now sent as H.264 video when the machine has `ffmpeg` (GPU encoding through VA-API where it works, otherwise x264) and the browser can decode it. Before, every change sent a full raw frame, which was seconds per update over a normal link. Machines without `ffmpeg`, and browsers without video decoding, keep the old raw mode. `MESHPILOT_H264=off` turns video off.

### Fixed
- A second screen request sent right after an update could be dropped, which stalled a client that asks again as soon as it has a picture.

## [0.5.5] - 2026-12-16

Same as 0.5.4, whose release build failed on a flaky test (fixed). 0.5.4 never had binaries, so use this one.

## [0.5.4] - 2026-12-16

### Fixed
- The mouse cursor now shows on KDE. The 0.5.3 fix painted it into the screenshot, but it was too small to see once the page scaled the screen down. The agent now sends the cursor as a shape and the browser draws a full-size arrow.

## [0.5.3] - 2026-12-16

### Fixed
- On KDE the mouse cursor is now shown in the remote screen. The screenshots left it out and the browser draws none of its own, so it was invisible.

## [0.5.2] - 2026-12-16

### Added
- KDE Plasma on Wayland. The agent takes screenshots through KWin's own screenshot interface and sends mouse and keyboard through KWin's fake-input protocol, so there is no PipeWire and no consent prompt. KDE only offers those to a program whose desktop entry asks for them, so `install-service` writes `~/.local/share/applications/meshpilot-agent.desktop` (and `uninstall` removes it); the agent also writes it itself if it is missing. Keys follow a US keyboard layout, so letters, digits, punctuation, function and arrow keys work, and characters outside ASCII do not. GNOME is still not supported.

### Changed
- A connection that opens and closes without sending anything (the server's online check) is no longer logged by the agent as a failed login.
- Agents now show whether they are really there. The Agents table checks each enrolled agent's address (it opens the port and closes it, sending nothing) and shows online or not answering, instead of calling everything that is enrolled "active". Connect only appears for agents that answer. When a connection fails, the page asks the server why and says it plainly: not answering at ADDRESS (with the command to check the service), revoked, or refused.

## [0.5.1] - 2026-12-16

### Added
- Release builds of the agent. Pushing a version tag builds static Linux binaries (amd64 and arm64) in CI after running the agent's tests, and attaches them to the release with a `SHA256SUMS` file and a GitHub build-provenance attestation (check with `gh attestation verify`). `meshpilot-agent --version` prints the version. The agent now builds on macOS and Windows too, but only Linux has a screen backend, so only Linux binaries are published.
- One-command install. The Machines page's Add agent button now shows a ready-to-paste command with the one-time code in it: `curl -fsSL https://SERVER/install | sh -s -- --server https://SERVER --code CODE`. The server serves the installer script at `/install` (public, since it is only a script; the code is the secret). The script, which runs as the logged-in user and refuses root, picks the right Linux build, downloads it from the GitHub release, refuses to install on a checksum mismatch, enrols with the code and installs a systemd user service that starts at login and restarts on failure. It listens on the machine's Tailscale address, never on every interface. `meshpilot-agent install-service` and `meshpilot-agent uninstall` do the service part by hand and the reverse; uninstall removes the service, the identity and the program, and says to revoke the machine on the Machines page.
- The agent works out its own address and its desktop. `enrol` and `install-service` use this machine's Tailscale address (port 5901) when none is given, and refuse rather than listen on every interface if there is none. When the service manager starts the agent before the desktop has shared its environment, or leaves values from an earlier login, the agent now finds the live Wayland or X session itself, so the service works without any manual setup. The installer no longer needs the address either.

## [0.5.0] - 2026-12-15

### Added
- Agent enrolment. On the Machines page, "Add an agent" creates a one-time code (stored hashed, valid for 10 minutes, works once, at most 5 open at a time). On the machine, `meshpilot-agent enrol --server URL --code CODE` makes the agent's own Ed25519 key pair, sends only the public key, and gets back a device ID and the server's public key, which it pins. The server has its own Ed25519 identity (`server_identity.key`, mode 0600), and both sides show a short fingerprint to compare. Agents are listed with their status and can be revoked at any time; the record stays for the audit trail. Wrong codes count against the client's address, and every enrolment, refusal and revocation is audited.
- `/api/agent/enrol` is the only `/api` route that works without a sign-in, because the code is the proof. A test fails if another one appears.
- New operations `devices.view`, `devices.enrol` and `devices.revoke`.
- Signed grants. Each connection to an agent starts with a grant the server signed for that device, that person and about 60 seconds (`MPG1.<payload>.<signature>`, Ed25519). The agent checks the signature against the server key it pinned, then the device, audience, version and lifetime (it refuses anything valid for more than 120 seconds, even if signed), and accepts each grant ID once. Small clock differences (30 s) are tolerated.
- `meshpilot-agent unenrol` removes the identity; the agent reads it on every connection, so it refuses everything at once.
- Screen connections to enrolled agents: `/ws/machine/<device id>`. The server checks the sign-in and role (`machines.connect`, a control operation), the Origin header, that the device is active, and, when the inventory knows the machine (matched by address), that it is not gone or stale, is yours and is online. It then signs a one-use grant for that device and person, connects to the agent, and only passes bytes through once the agent answers `OK`. The agent's address must be an IP literal in the loopback, tailnet or private ranges, so an enrolled device cannot make the server connect anywhere else.
- Audit: every attempt is recorded (`machines.connect` with the device, the decision such as `revoked`, `bad_origin`, `offline` or `unreachable`, and the grant ID, which also appears in the agent's own log), and `machines.disconnect` records how long the session lasted. Denied attempts by a signed-in account are now recorded for `/ws/desktop` too, and so are its successful connections.
- Linux screen and input in the agent, with no C libraries. It picks the backend from the session (`WAYLAND_DISPLAY`, then `DISPLAY`; `--backend x11|wayland` and `--display` override). X11 (Xorg and Xwayland) uses the X server's own capture and the XTEST extension, and follows resolution changes. Wayland on wlroots compositors (labwc, Sway, Hyprland, river) uses wlr-screencopy plus the virtual pointer and virtual keyboard protocols; keys use a private keymap, so any character types whatever the host layout, and the wheel works. Clipboard text from the viewer is passed to `wl-copy` or `xclip` or `xsel` when one is installed. A user-service unit is in `agent/contrib/`.
- Not yet: KDE Plasma and GNOME, which do not offer those Wayland protocols and need the desktop portal (planned as its own change). Without a graphical session the agent now says so and exits instead of serving a test screen; `--demo` still serves one.
- Connect buttons. Each active agent in the Agents table, and each online machine you own that has an agent, now has a Connect button. It opens `#desktop?d=<agent id>`, a bookmarkable address that shows that machine's screen through the server (`/ws/machine/<id>`). Plain `#desktop` is still the Pi's own screen. `/api/machines` now carries `agent` and `can_connect`, worked out with the same rules the server applies when you click, which it checks again then.

### Changed
- Breaking, agent: the shared-token preamble (`MPAGENT1`, `--hash`) is gone. The agent refuses to start until it is enrolled. Connections now go through `/ws/machine/<id>`.

## [0.4.0] - 2026-12-15

The control plane release. Breaking changes: `CONNECTOR_API` is now 2, `controllable` and the probe's `ports` map are gone, and the folder layout changed (start with `python -m meshpilot`).

### Changed
- Machines are now resources. Providers report what they saw (observations), and an inventory merges them into one resource per real machine, keeping the list on disk (`inventory.json`) so a failing provider no longer makes machines vanish. A resource has a `state`: `online`, `offline`, `stale` (its provider cannot be reached, so the status is unknown) or `gone` (no provider reports it; forgotten after 30 days). The same machine reported by two providers merges when they share a DNS name or an address, and counts as yours only if every provider says so. Breaking for connector authors: `CONNECTOR_API` is now 2 and providers return `Observation` objects instead of `Machine`. The `controllable` flag is gone from `/api/machines` (authorization decides, see `authz.py`), and `/api/machines/probe` no longer returns the old `ports` map. Scans of `stale` and `gone` machines are refused with `stale_inventory` and `gone`.
- Every API route now declares the operation it performs (for example `fs.delete`, `power.control`, `audit.view`), and the server checks the signed-in account's role against it before the route runs. Operations fall into five risk classes: read, sensitive (files, logs, accounts, the audit log, sessions), write, destructive and control. A viewer account may only read, and gets `403` with a `role_*` code for everything else. Today the one admin account is allowed everything, so nothing changes for you. A test fails if any route is added without a declared operation. The remote-desktop socket is covered too.
- Every API request now gets an operation ID, returned in the `X-Operation-Id` response header. State-changing requests, audited reads and anything refused by policy are written to the audit log with that ID, the operation name, who did it, which resource it touched (`host` or a machine ID), the authorization decision (`ok` or a denial code such as `role_destructive` or `foreign_machine`), the outcome and how long it took. The Activity page has a new Operation column, with the full record in its tooltip. Older entries have none of these fields and still verify, because the hash chain is unchanged.
- The sign-in throttle was rebuilt. It used to forget everything on restart and was keyed on the proxy's address, so one person guessing passwords locked out everyone behind the same proxy. It now keys on the real client address (the last `X-Forwarded-For` entry, trusted only from the local proxy), keeps its counts in `throttle.db` so a restart does not reset them, and records throttled attempts in the audit log. Five failures in five minutes still lock that client out.
- The folder layout is tidier. The server code, templates and static files now live in the `meshpilot/` package, `set_password.py` and the UI audit script moved to `scripts/`, and your config, databases and audit log default to `data/`. Breaking: start the server with `python -m meshpilot` (not `python app.py`), run `python scripts/set_password.py`, and move your existing `config.json`, `audit.log`, `sessions.db` and `metrics.db` into `data/` (or set `MESHPILOT_STATE_DIR` to the old folder). A service unit that ran `import app` must now run `from meshpilot.app import app`.
- Logins are now sessions kept on the server (`sessions.db`, next to `metrics.db`). The cookie holds only a random token, and the server stores only its hash. A session ends at logout, after 2 hours without activity, or 12 hours after sign-in, whichever comes first. Set `session_idle_seconds` and `session_max_seconds` in `config.json` to change this. Everyone is signed out once when you update. Setting a password with `set_password.py` also signs everyone out.
- The session cookie gets the `Secure` flag when the browser reached Mesh Pilot over HTTPS, directly or through a proxy on the same machine such as `tailscale serve`. Plain HTTP still works.
- Runtime state can live elsewhere: set `MESHPILOT_STATE_DIR` to move `config.json`, `audit.log`, `sessions.db` and `metrics.db`. The default is the code folder, as before.
- `/api/machines` now includes each machine's `capabilities`. `/api/machines/probe` returns `capabilities` and a `code` on denial.
- `python app.py` now listens on `127.0.0.1` by default. Set `MESHPILOT_HOST` and `MESHPILOT_PORT` to change it. Breaking for anyone who relied on the old `0.0.0.0` default.

### Added
- Signed-in sessions on the Activity page: see each device, when it signed in and was last active, and sign one or all others out. `/api/sessions`, `/api/sessions/revoke` and `/api/sessions/revoke-others` do the same. A refused cookie is recorded in the audit log as `session.rejected`.
- Capability records. A scan now says what each machine really supports and how sure it is: `detected` (a port is open), `available` (the service answered with its own greeting, checked for SSH, VNC, RDP and ADB), `unavailable` or `error`, each with evidence, a confidence level and an expiry (five minutes). Results are kept between page refreshes and the Machines page shows them, with the evidence in a tooltip.
- `authz.py`: one place that decides who may view, scan or use a machine, with a stable reason code for every denial. The probe route uses it. Ownership, online state, role and capability freshness are checked in that order.
- `agent/`: the core of the Mesh Pilot agent, a Go program that serves a machine's screen over RFB so the existing noVNC client works unchanged. It checks a token on every connection, handles pixel formats, resizing, pointer, keyboard and clipboard, and has pluggable screen and input backends. No real screen backend yet: `--demo` serves a synthetic screen.
- README rewritten for public release, plus SECURITY.md, CONTRIBUTING.md, CODE_OF_CONDUCT.md, issue templates and a pull request template.

## [0.3.0] - 2026-11-19

### Added
- Encrypted credential vault (`credvault.py`): AES-256-GCM, key in `vault.key` (0600), versioned file format with automatic migration on open.
- Audit log (`audit.py`, `audit.log`): sign-ins, sign-outs, every state-changing API call, file downloads and vault access. Entries are hash-chained, so edits or deletions are detected. Only whitelisted fields are stored, never secrets.
- Activity page that shows the log, newest first, and warns when the chain is broken.

## [0.2.0] - 2026-11-19

### Changed
- The UI, login page, web app manifest and password script now say Mesh Pilot instead of Pi Monitor.
- The request header that guards state-changing calls is now `X-Requested-With: MeshPilot`.
- The service-control page also refuses to stop or disable a `meshpilot` unit.

## [0.1.0] - 2026-11-19

### Added
- Connector layer with stable provider and connector interfaces (`connectors/`).
- Tailscale discovery through the local API socket. It needs no CLI and makes no network calls.
- Machines page listing every node with its OS, status, owner and address.
- On-demand protocol probe (SSH, RDP, VNC, ADB) for online machines you own.
- Devices owned by other accounts are listed as view only, and the server refuses to probe them.

### Changed
- The Pi Monitor console is now the base of this repository.
