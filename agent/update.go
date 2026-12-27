package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Self-update trusts one thing: a manifest signed with the release key. The manifest names the version and the
// SHA-256 of every binary, so neither the download host nor the server that asked for the update can choose what
// gets installed, and an older signed release cannot be put back.
//
//	version 0.8.0
//	<sha256>  meshpilot-agent-linux-amd64
//	<sha256>  meshpilot-agent-linux-arm64
//	<sha256>  meshpilot-agent-windows-amd64.exe
const manifestDomain = "meshpilot-release-v1\n" // must match scripts/sign_release.py

// releaseKey is the public half of the release key (base64, raw Ed25519).
var releaseKey = "qJzrE+l4QtqOF/l5PhJpIX/YNqAzFcmVuYIondykJrs="

const releaseBase = "https://github.com/tech-house-blr/meshpilot/releases/latest/download"

const (
	maxManifest = 64 << 10
	maxBinary   = 128 << 20
)

var errCurrent = errors.New("already up to date")

type manifest struct {
	Version string
	Sums    map[string]string
}

func verifyManifest(data, sig []byte, key string) (*manifest, error) {
	pub, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("this build has no usable release key")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || !ed25519.Verify(pub, append([]byte(manifestDomain), data...), raw) {
		return nil, errors.New("the release signature is not valid")
	}
	m := &manifest{Sums: map[string]string{}}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) != 2:
		case f[0] == "version":
			m.Version = f[1]
		default:
			m.Sums[f[1]] = strings.ToLower(f[0])
		}
	}
	if _, ok := parseVersion(m.Version); !ok || len(m.Sums) == 0 {
		return nil, errors.New("the release manifest is incomplete")
	}
	return m, nil
}

func parseVersion(v string) (out [3]int, ok bool) {
	p := strings.Split(v, ".")
	if len(p) != 3 {
		return out, false
	}
	for i := range p {
		n, err := strconv.Atoi(p[i])
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func newer(candidate, current [3]int) bool {
	for i := range candidate {
		if candidate[i] != current[i] {
			return candidate[i] > current[i]
		}
	}
	return false
}

func download(client *http.Client, url string, limit int64, to io.Writer) error {
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	n, err := io.Copy(to, io.LimitReader(resp.Body, limit+1))
	if err == nil && n > limit {
		err = fmt.Errorf("%s is larger than allowed", url)
	}
	return err
}

// fetchRelease puts the verified new binary next to exe and returns its path and version. Nothing is replaced.
func fetchRelease(base, key, current, exe string) (string, string, error) {
	cur, ok := parseVersion(current)
	if !ok {
		return "", "", fmt.Errorf("version %q is not a release build, so it does not update itself", current)
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	var data, sig strings.Builder
	if err := download(client, base+"/MANIFEST", maxManifest, &data); err != nil {
		return "", "", fmt.Errorf("no signed release found: %w", err)
	}
	if err := download(client, base+"/MANIFEST.sig", maxManifest, &sig); err != nil {
		return "", "", fmt.Errorf("the release is not signed yet: %w", err)
	}
	m, err := verifyManifest([]byte(data.String()), []byte(sig.String()), key)
	if err != nil {
		return "", "", err
	}
	next, _ := parseVersion(m.Version)
	if !newer(next, cur) {
		return "", m.Version, errCurrent
	}
	name := assetName(runtime.GOOS, runtime.GOARCH)
	want := m.Sums[name]
	if want == "" {
		return "", "", fmt.Errorf("release %s has no build for %s/%s", m.Version, runtime.GOOS, runtime.GOARCH)
	}
	f, err := os.CreateTemp(filepath.Dir(exe), assetName(runtime.GOOS, "new-*"))
	if err != nil {
		return "", "", err
	}
	path := f.Name()
	fail := func(e error) (string, string, error) { f.Close(); os.Remove(path); return "", "", e }
	h := sha256.New()
	if err := download(client, base+"/"+name, maxBinary, io.MultiWriter(f, h)); err != nil {
		return fail(err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fail(fmt.Errorf("checksum mismatch for %s", name))
	}
	if err := makeExecutable(f); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		return fail(err)
	}
	check := exec.Command(path, "--version")
	hideWindow(check)
	out, err := check.Output()
	if err != nil || strings.TrimSpace(string(out)) != "meshpilot-agent "+m.Version {
		return fail(fmt.Errorf("the downloaded program does not run as version %s", m.Version))
	}
	return path, m.Version, nil
}

// assetName is the release file for a system. Windows only runs a program whose name ends in .exe.
func assetName(goos, goarch string) string {
	name := "meshpilot-agent-" + goos + "-" + goarch
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// service is what the updater needs from the service manager, so tests can stand in for it.
type service interface {
	Installed() bool
	Active() bool
	// Restart starts the program now at exe again, including anything the desktop needs to trust it.
	Restart(exe string) error
	// Healthy waits until the running agent reports itself ready as this version and stays up.
	Healthy(version string) bool
}

// updateStatus is the last update's outcome, kept in the state folder and shown on the Machines page.
type updateStatus struct {
	State   string `json:"state"` // running, ok, current, failed or rolled_back
	From    string `json:"from"`
	To      string `json:"to,omitempty"`
	Message string `json:"message,omitempty"`
	Time    int64  `json:"time"`
}

func writeStatus(dir string, s updateStatus) {
	s.Time = time.Now().Unix()
	b, _ := json.Marshal(s)
	tmp := filepath.Join(dir, ".update.tmp")
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, filepath.Join(dir, "update.json"))
	}
}

func readStatus(dir string) *updateStatus {
	b, err := os.ReadFile(filepath.Join(dir, "update.json"))
	var s updateStatus
	if err != nil || json.Unmarshal(b, &s) != nil {
		return nil
	}
	return &s
}

// readyPid is the process that reported itself ready as this version, or 0.
func readyPid(state, version string) int {
	b, err := os.ReadFile(readyPath(state))
	f := strings.Fields(string(b))
	if err != nil || len(f) != 2 || f[0] != version {
		return 0
	}
	pid, _ := strconv.Atoi(f[1])
	return pid
}

// runUpdate replaces exe with the latest signed release and puts the old program back if the new one does not
// come up. It runs as the old program, in its own process, so it survives the service restart.
func runUpdate(base, key, current, exe, state string, svc service) updateStatus {
	st := updateStatus{State: "running", From: current}
	done := func(result, msg string) updateStatus {
		st.State, st.Message = result, msg
		writeStatus(state, st)
		return st
	}
	writeStatus(state, st)
	installed := svc.Installed()
	if installed && !svc.Active() {
		return done("failed", "the service is not running, so a new version could not be checked; start it first")
	}
	next, version, err := fetchRelease(base, key, current, exe)
	st.To = version
	if errors.Is(err, errCurrent) {
		return done("current", "already up to date")
	}
	if err != nil {
		return done("failed", err.Error())
	}
	if err := swapIn(exe, next); err != nil {
		os.Remove(next)
		return done("failed", err.Error())
	}
	if !installed {
		return done("ok", "replaced; restart the agent to use it (the old program is "+exe+".prev)")
	}
	writeStatus(state, st)
	err = svc.Restart(exe)
	if err == nil && svc.Healthy(version) {
		return done("ok", "")
	}
	why := "version " + version + " did not come up"
	if err != nil {
		why += ": " + err.Error()
	}
	if err := restorePrev(exe); err != nil {
		return done("failed", why+"; restoring the old program failed: "+err.Error())
	}
	if err := svc.Restart(exe); err != nil || !svc.Healthy(current) {
		return done("failed", why+"; the old version was restored but has not reported ready, check the service")
	}
	return done("rolled_back", why+"; "+current+" was restored")
}
