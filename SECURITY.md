# Security Policy

Mesh Pilot is pre-1.0. Its sign-in, session handling, credential vault and audit log are custom to this project and have not been independently audited. A first-draft threat model is in [docs/THREAT_MODEL.md](docs/THREAT_MODEL.md). Do not rely on Mesh Pilot for high-stakes use yet.

## Supported versions

Only the latest release gets fixes. Please update before reporting.

## Reporting a vulnerability

Please do not open a public issue. Use GitHub's private vulnerability reporting (Security tab, "Report a vulnerability") on this repository. Include what you found, the version or commit, steps to reproduce and the impact you see.

You can expect an acknowledgement within a few days, and updates until a fix is released. Fixes are made on a best-effort basis by a small team. We credit reporters in the release notes unless you prefer not to be named.

## Scope

In scope: sign-in and session handling, the credential vault, the audit log, the file, process, service and power APIs, the Tailscale connector and the agent.
Out of scope: issues that need an already signed-in admin acting as intended, attacks that need a compromised host, Tailscale itself, and bugs in bundled third-party code such as noVNC (please report those upstream).

## What to know before using it

- Mesh Pilot can read and delete files, stop processes and services, and power off the machine it runs on, behind one admin password. Use a strong one.
- Run it only on a private network, for example behind `tailscale serve`. It listens on loopback by default. If you set `MESHPILOT_HOST=0.0.0.0`, firewall it.
- Keep everything in `data/` (config, vault key, audit log, databases) private. It is git-ignored.
- The audit log is hash-chained, so edits and deletions are detected, but it cannot protect you if the host itself is fully compromised. The vault key lives on the same host.
- Devices owned by other accounts on your tailnet are view only.
