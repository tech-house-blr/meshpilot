<p align="center">
  <img src="meshpilot/static/favicon.svg" alt="Mesh Pilot" width="128" height="128">
</p>

<h1 align="center">Mesh Pilot</h1>

<p align="center">
  A self-hosted console for the machines on your private mesh VPN.<br>
  See them, check on them, and reach them from one web page.
</p>

<p align="center">
  <a href="https://github.com/tech-house-blr/meshpilot/releases/latest"><img src="https://img.shields.io/github/v/release/tech-house-blr/meshpilot" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue" alt="License: Apache-2.0"></a>
</p>

Mesh Pilot runs on one machine in your tailnet and finds every other device on it. For each device it shows what it is and whether it is online, and it lets you check, monitor and control the ones you own from a browser: its screen, and the state of its agent. Nothing has to be exposed to the public internet, and nothing runs in someone else's cloud.

> **Status: early development (pre-1.0).** Interfaces, config and file formats can change between minor releases, and the [changelog](CHANGELOG.md) calls out breaking changes. Mesh Pilot can view and control the screens of your machines, behind a single admin password. Run it only inside your private network, never on the public internet. The security design has not been independently reviewed.

## Features

- **Finds your devices by itself.** It reads the local Tailscale API socket, so there is nothing to install on each device. You get the OS, status, owner and address of every machine. Devices owned by other accounts are view only.
- **Says what each machine can really do.** A scan records what a machine supports (SSH, VNC, RDP, ADB), whether the service actually answered, how sure that is and when the answer expires. The Machines page shows it, with the evidence in a tooltip.
- **One view of your machines.** The Overview lists what you can connect to now, what is offline, what needs attention and what happened recently. A machine running the agent opens its screen in the browser through noVNC.
- **An encrypted credential vault.** AES-256-GCM, with a versioned file format that migrates itself on startup.
- **A tamper-evident audit log.** Sign-ins, every state-changing call and vault access go into a hash-chained log. The Activity page warns you when the chain is broken.
- **Real sessions.** The cookie holds only a random token and the server keeps only its hash. Sessions end at logout, after 2 hours idle or after 12 hours, and you can see and end other signed-in devices from the Activity page.
- **One rule for who may do what.** `authz.py` decides who can view, scan or use a machine, and every denial has a stable reason code.

## Quick start

You need Linux, Python 3.11 or newer, and [Tailscale](https://tailscale.com) running on the machine.

```sh
git clone https://github.com/tech-house-blr/meshpilot.git
cd meshpilot
python3 -m venv venv
./venv/bin/pip install -r requirements.txt
./venv/bin/python scripts/set_password.py   # creates data/config.json and sets the admin password
./venv/bin/python -m meshpilot              # listens on 127.0.0.1:8080
```

Open `http://127.0.0.1:8080` and sign in. To reach it from your other devices, put it behind `tailscale serve`, which also gives you HTTPS:

```sh
tailscale serve --bg --https=443 http://127.0.0.1:8080
```

Or set `MESHPILOT_HOST` (and optionally `MESHPILOT_PORT`) to listen on another address. If you bind to `0.0.0.0`, firewall it.

## How it works

```
 browser                 Mesh Pilot server                         your machines
 -------                 -----------------                         -------------
 web console  <------>   sessions, authz, audit log  ----------->   SSH / RDP / VNC / ADB probes
                         credential vault                          noVNC desktop
                              |
                              v
                         Tailscale connector  --- local socket --->  your tailnet
```

- **Discovery.** The Tailscale connector asks the local Tailscale daemon for the list of devices, over its local socket.
- **Agentless first.** It uses each device's own protocol (VNC, ADB, SSH) before asking for an agent.
- **The agent.** For devices with no usable protocol, `agent/` holds the start of a small Go program that serves a screen over RFB, so the existing noVNC client works unchanged. It enrols with a one-time code, pins the server's key, and accepts a connection only with a short-lived grant signed by that server. It serves real desktops on Linux (X11, wlroots and KDE Plasma) and on Windows. On request it updates itself from a signed release and goes back to the old version if the new one does not start.
- **Trust.** Being on the tailnet is a fact about connectivity, not permission. Every action goes through the admin session and `authz.py`, and the audit log records it.

### What the agent installs

`install-service`, which the installers run, installs `ffmpeg` if it is missing, because H.264 is much faster than screenshots: with winget (`Gyan.FFmpeg`) on Windows, and with apt, dnf (`ffmpeg-free`), pacman or zypper on Linux, through `sudo`, only when there is a terminal to type the password in (otherwise it prints the command). On KDE it also installs the missing GStreamer packages for live video (apt, dnf and pacman). `--no-ffmpeg` (`-NoFFmpeg` on `install.ps1`) skips all of this, and a failed install leaves a working agent that sends screenshots. Self-update never installs anything.

### The Windows agent

For 64-bit x86 Windows. Its files are in `%LOCALAPPDATA%\MeshPilot` (program) and `%LOCALAPPDATA%\meshpilot-agent` (identity, private to your user, and `agent.log`). It starts when you sign in, through your user's Run key, and runs in your desktop session.

- The lock screen, the sign-in screen and UAC prompts are on Windows' secure desktop, which the agent can neither see nor control. After a restart it is unreachable until you sign in.
- Windows ignores input the agent sends to programs running as administrator.
- Windows Firewall may block the server. `install-service` prints a rule that allows your tailnet only; adding it needs an administrator.
- The clipboard goes from the browser to the machine only, and only as Latin-1 text (a limit of the protocol).
- The program is not Authenticode-signed, so SmartScreen or antivirus software may object to it.

## Configuration

`scripts/set_password.py` creates `data/config.json`. These keys are optional:

| Key | Meaning |
|---|---|
| `session_idle_seconds` | Sign a session out after this long without activity (default 7200) |
| `session_max_seconds` | Sign a session out this long after sign-in, whatever it does (default 43200) |

Environment variables:

| Variable | Meaning |
|---|---|
| `MESHPILOT_HOST` | Address to listen on (default `127.0.0.1`) |
| `MESHPILOT_PORT` | Port to listen on (default `8080`) |
| `MESHPILOT_STATE_DIR` | Where `config.json`, `audit.log`, `sessions.db` and `metrics.db` live (default: `data/`) |

Setting a password with `scripts/set_password.py` signs everyone out. Keep everything in `data/` private. It is git-ignored.

## Testing

```sh
./venv/bin/python -m pytest tests
```

The agent has its own Go tests: `cd agent && go test ./...`.

## Repository layout

| Path | What it is |
|---|---|
| `meshpilot/` | The Python package. `app.py` is the Flask server (pages, APIs, host console) |
| `meshpilot/authz.py` | Who may view, scan or use a machine, with a reason code for every denial |
| `meshpilot/sessions.py` | Server-side sessions |
| `meshpilot/credvault.py` | The encrypted credential vault |
| `meshpilot/audit.py` | The hash-chained audit log |
| `meshpilot/connectors/` | Device discovery (Tailscale) and capability records |
| `meshpilot/templates/`, `meshpilot/static/` | The web console, including noVNC |
| `agent/` | The Mesh Pilot agent, in Go: RFB server with pluggable screen and input backends |
| `scripts/` | `set_password.py` and the UI audit script |
| `data/` | Your config, databases and audit log. Created on first run, git-ignored |
| `tests/` | The test suite |
| `docs/` | Roadmap, threat model, gap analysis |

## Documentation

- [Roadmap](docs/ROADMAP.md): what each release is for
- [Threat model](docs/THREAT_MODEL.md): first draft, what is protected and what is not
- [Gap analysis](docs/GAP_ANALYSIS.md): where the code stands against the target
- [Changelog](CHANGELOG.md): what changed in each release

## Roadmap

Next: Windows, macOS and GNOME screens, then mobile, plugins, and a reviewed threat model with stable formats for 1.0. Details are in [docs/ROADMAP.md](docs/ROADMAP.md).

## Contributing

Issues and pull requests are welcome; please open an issue first for anything large. Work happens on a feature branch with conventional commit messages, and `pytest tests` should pass. See [CONTRIBUTING.md](CONTRIBUTING.md), and please follow the [Code of Conduct](CODE_OF_CONDUCT.md).

## Security

Please report vulnerabilities privately through GitHub's private vulnerability reporting; see [SECURITY.md](SECURITY.md). Authentication, the vault and the audit log have not been independently audited.

## License

[Apache-2.0](LICENSE). Part of the Mesh family (with [Meshwav](https://github.com/tech-house-blr/meshwav)), by [Tech House BLR](https://github.com/tech-house-blr).
