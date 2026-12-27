#!/usr/bin/env python3
"""Sign a published release so agents will update to it.  Usage: scripts/sign_release.py v0.8.0 [--upload]

Only binaries rebuilt here from the tag are signed: the script builds them, checks they are byte-identical to the
ones CI attached to the release, and signs their hashes. A release asset that was swapped on GitHub is not signed.
The private key stays on the signing machine (MESHPILOT_RELEASE_KEY, default ~/.config/meshpilot/release.key)."""
import base64, hashlib, os, re, subprocess, sys, tempfile
from pathlib import Path

from cryptography.hazmat.primitives import serialization

DOMAIN = b"meshpilot-release-v1\n"   # must match agent/update.go
# (GOOS, GOARCH): must match the builds in .github/workflows/agent-release.yml
TARGETS = (("linux", "amd64"), ("linux", "arm64"), ("windows", "amd64"))
ROOT = Path(__file__).resolve().parent.parent


def manifest(version, binaries):
    """binaries: {file name: bytes}."""
    lines = [f"version {version}"] + [f"{hashlib.sha256(binaries[n]).hexdigest()}  {n}" for n in sorted(binaries)]
    return ("\n".join(lines) + "\n").encode()


def asset(goos, arch):
    return f"meshpilot-agent-{goos}-{arch}" + (".exe" if goos == "windows" else "")


def sign(key, data):
    return base64.b64encode(key.sign(DOMAIN + data))


def load_key():
    path = os.environ.get("MESHPILOT_RELEASE_KEY") or os.path.expanduser("~/.config/meshpilot/release.key")
    return serialization.load_pem_private_key(Path(path).read_bytes(), None)


def run(*args, **kw):
    subprocess.run(args, check=True, **kw)


def main(tag, upload):
    if not re.fullmatch(r"v\d+\.\d+\.\d+", tag):
        sys.exit("give the release tag, such as v0.8.0")
    version, key = tag[1:], load_key()
    with tempfile.TemporaryDirectory() as tmp:
        tmp = Path(tmp)
        src, out, published = tmp / "src", tmp / "out", tmp / "published"
        run("git", "-C", str(ROOT), "fetch", "--quiet", "origin", "tag", tag)
        run("git", "clone", "--quiet", "--branch", tag, "--depth", "1", ROOT.as_uri(), str(src))
        go = re.search(r"^toolchain go(\S+)", (src / "agent/go.mod").read_text(), re.M).group(1)
        env = dict(os.environ, CGO_ENABLED="0", GOTOOLCHAIN=f"go{go}")
        built = {}
        for goos, arch in TARGETS:
            name = asset(goos, arch)
            run("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", f"-s -w -X main.version={version}",
                "-o", str(out / name), ".", cwd=src / "agent", env=dict(env, GOOS=goos, GOARCH=arch))
            built[name] = (out / name).read_bytes()
        run("gh", "release", "download", tag, "--dir", str(published), "--pattern", "meshpilot-agent-*", cwd=ROOT)
        for name, data in built.items():
            if (published / name).read_bytes() != data:
                sys.exit(f"{name} on the release differs from the build of {tag}; nothing was signed")
        data = manifest(version, built)
        (out / "MANIFEST").write_bytes(data)
        (out / "MANIFEST.sig").write_bytes(sign(key, data))
        print(data.decode(), end="")
        if upload:
            run("gh", "release", "upload", tag, str(out / "MANIFEST"), str(out / "MANIFEST.sig"), "--clobber", cwd=ROOT)
            print(f"signed manifest attached to {tag}")
        else:
            print("builds match and the manifest signs; run again with --upload to publish it")


if __name__ == "__main__":
    if len(sys.argv) < 2:
        sys.exit(__doc__)
    main(sys.argv[1], "--upload" in sys.argv[2:])
