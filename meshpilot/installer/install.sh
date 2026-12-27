#!/bin/sh
# MeshPilot agent installer (Linux). Usage, as shown on the Machines page:
#   curl -fsSL https://YOUR-SERVER/install | sh -s -- --server https://YOUR-SERVER --code CODE
# It downloads the agent, checks its SHA-256, enrols it with your one-time code and starts it as a user service.
# If ffmpeg is missing it installs it with your package manager (asking for your sudo password); --no-ffmpeg skips that.
# Read it first if you like: it is this file; besides the agent, only that package manager is run.
set -eu

REPO="tech-house-blr/meshpilot"
SERVER=""; CODE=""; ADDR=""; NAME=""; BASE=""; NOFFMPEG=""; ALLOW_ROOT=0; VERSION="latest"

die() { echo "meshpilot-install: $*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --server) SERVER="$2"; shift 2 ;;
    --code) CODE="$2"; shift 2 ;;
    --addr) ADDR="$2"; shift 2 ;;       # this machine's address, if it has no Tailscale
    --name) NAME="$2"; shift 2 ;;
    --version) VERSION="$2"; shift 2 ;; # a release such as 0.5.1; default is the latest
    --base) BASE="$2"; shift 2 ;;       # download from another place (a folder URL holding the binaries and SHA256SUMS)
    --allow-root) ALLOW_ROOT=1; shift ;;
    --no-ffmpeg) NOFFMPEG="--no-ffmpeg"; shift ;;  # do not install ffmpeg or the live video packages
    -h|--help) sed -n '2,5p' "$0" 2>/dev/null || true; exit 0 ;;
    *) die "unknown option $1" ;;
  esac
done

[ -n "$SERVER" ] && [ -n "$CODE" ] || die "need --server URL and --code CODE (the Machines page shows the full command)"
[ "$(uname -s)" = "Linux" ] || die "this installer supports Linux only for now"
if [ "$(id -u)" = "0" ] && [ "$ALLOW_ROOT" != "1" ]; then
  die "run this as the user who is logged in to the desktop, not as root: the agent has to run inside that session to see the screen (--allow-root overrides)"
fi

case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) die "no build for $(uname -m)" ;;
esac

command -v systemctl >/dev/null 2>&1 || die "systemd is needed to run the agent as a service"
if command -v curl >/dev/null 2>&1; then GET() { curl -fsSL "$1" -o "$2"; }
elif command -v wget >/dev/null 2>&1; then GET() { wget -q "$1" -O "$2"; }
else die "curl or wget is needed"; fi

if [ -z "$BASE" ]; then
  if [ "$VERSION" = "latest" ]; then BASE="https://github.com/$REPO/releases/latest/download"
  else BASE="https://github.com/$REPO/releases/download/v${VERSION#v}"; fi
fi

# The agent works out this machine's Tailscale address itself unless --addr is given.
if [ -n "$ADDR" ]; then set -- --addr "$ADDR"; else set --; fi
if [ -n "$NAME" ]; then set -- "$@" --name "$NAME"; fi

TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
FILE="meshpilot-agent-linux-$ARCH"
echo "Downloading $FILE ($VERSION)..."
GET "$BASE/$FILE" "$TMP/$FILE" || die "download failed from $BASE"
GET "$BASE/SHA256SUMS" "$TMP/SHA256SUMS" || die "could not download SHA256SUMS"
WANT="$(grep " $FILE\$" "$TMP/SHA256SUMS" | awk '{print $1}' | head -n 1)"
[ -n "$WANT" ] || die "SHA256SUMS has no entry for $FILE"
GOT="$(sha256sum "$TMP/$FILE" | awk '{print $1}')"
[ "$WANT" = "$GOT" ] || die "checksum mismatch (expected $WANT, got $GOT); nothing was installed"
echo "Checksum OK."
if command -v gh >/dev/null 2>&1 && gh attestation verify "$TMP/$FILE" --repo "$REPO" >/dev/null 2>&1; then
  echo "Build provenance verified with gh."
else
  echo "Build provenance not checked (needs the gh CLI). To check it yourself: gh attestation verify $FILE --repo $REPO"
fi

DEST="${XDG_BIN_HOME:-$HOME/.local/bin}"; mkdir -p "$DEST"
install -m 0755 "$TMP/$FILE" "$DEST/meshpilot-agent.new" && mv -f "$DEST/meshpilot-agent.new" "$DEST/meshpilot-agent"

"$DEST/meshpilot-agent" enrol --server "$SERVER" --code "$CODE" "$@"
if [ -n "$ADDR" ]; then set -- --listen "$ADDR"; else set --; fi
"$DEST/meshpilot-agent" install-service "$@" $NOFFMPEG

echo
echo "Done. It should appear as active under Agents on the Machines page. Compare the fingerprint above with the one shown there."
echo "Remove it later with: $DEST/meshpilot-agent uninstall   (then revoke it on the Machines page)"
