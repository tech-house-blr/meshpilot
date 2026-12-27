package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

type fakeService struct {
	installed, active bool
	healthy           map[string]bool
	restarts          int
}

func (f *fakeService) Installed() bool       { return f.installed }
func (f *fakeService) Active() bool          { return f.active }
func (f *fakeService) Restart(string) error  { f.restarts++; return nil }
func (f *fakeService) Healthy(v string) bool { return f.healthy[v] }

// release serves a signed release of `version` whose program is a script printing that version.
func release(t *testing.T, version string, tamper func(files map[string][]byte)) (string, string) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake program is a shell script")
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	name := assetName(runtime.GOOS, runtime.GOARCH)
	bin := []byte("#!/bin/sh\necho meshpilot-agent " + version + "\n")
	m := []byte(fmt.Sprintf("version %s\n%x  %s\n", version, sha256.Sum256(bin), name))
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, append([]byte(manifestDomain), m...)))
	files := map[string][]byte{"MANIFEST": m, "MANIFEST.sig": []byte(sig), name: bin}
	if tamper != nil {
		tamper(files)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := files[filepath.Base(r.URL.Path)]; ok {
			w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	return s.URL, base64.StdEncoding.EncodeToString(pub)
}

func oldExe(t *testing.T) string {
	exe := filepath.Join(t.TempDir(), "meshpilot-agent")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

func contents(t *testing.T, p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUpdateInstallsASignedNewerRelease(t *testing.T) {
	base, key := release(t, "0.9.0", nil)
	exe, state := oldExe(t), t.TempDir()
	st := runUpdate(base, key, "0.8.0", exe, state, &fakeService{installed: true, active: true, healthy: map[string]bool{"0.9.0": true}})
	if st.State != "ok" || contents(t, exe) == "old" || contents(t, exe+".prev") != "old" || readStatus(state).State != "ok" {
		t.Fatalf("%+v", st)
	}
}

func TestUpdateRollsBackWhenTheNewVersionDoesNotComeUp(t *testing.T) {
	base, key := release(t, "0.9.0", nil)
	exe := oldExe(t)
	svc := &fakeService{installed: true, active: true, healthy: map[string]bool{"0.8.0": true}}
	st := runUpdate(base, key, "0.8.0", exe, t.TempDir(), svc)
	if st.State != "rolled_back" || contents(t, exe) != "old" || svc.restarts != 2 {
		t.Fatalf("%+v", st)
	}
}

func TestUpdateRefuses(t *testing.T) {
	cases := map[string]struct {
		version, current, want string
		tamper                 func(map[string][]byte)
		otherKey               bool
	}{
		"an altered manifest": {"0.9.0", "0.8.0", "failed", func(f map[string][]byte) { f["MANIFEST"] = append(f["MANIFEST"], '\n') }, false},
		"a missing signature": {"0.9.0", "0.8.0", "failed", func(f map[string][]byte) { delete(f, "MANIFEST.sig") }, false},
		"another signing key": {"0.9.0", "0.8.0", "failed", nil, true},
		"an altered program":  {"0.9.0", "0.8.0", "failed", func(f map[string][]byte) { f[assetName(runtime.GOOS, runtime.GOARCH)] = []byte("evil") }, false},
		"an older release":    {"0.7.0", "0.8.0", "current", nil, false},
		"the same release":    {"0.8.0", "0.8.0", "current", nil, false},
		"a development build": {"0.9.0", "dev", "failed", nil, false},
	}
	for name, c := range cases {
		base, key := release(t, c.version, c.tamper)
		if c.otherKey {
			_, key = release(t, c.version, nil)
		}
		exe := oldExe(t)
		svc := &fakeService{installed: true, active: true}
		st := runUpdate(base, key, c.current, exe, t.TempDir(), svc)
		if st.State != c.want || contents(t, exe) != "old" || svc.restarts != 0 {
			t.Errorf("%s: %+v", name, st)
		}
		if left, _ := os.ReadDir(filepath.Dir(exe)); len(left) != 1 {
			t.Errorf("%s: left files behind", name)
		}
	}
}

func TestUpdateNeedsARunningServiceToCheckAgainst(t *testing.T) {
	exe := oldExe(t)
	st := runUpdate("http://127.0.0.1:1", releaseKey, "0.8.0", exe, t.TempDir(), &fakeService{installed: true})
	if st.State != "failed" || contents(t, exe) != "old" {
		t.Fatalf("%+v", st)
	}
}
