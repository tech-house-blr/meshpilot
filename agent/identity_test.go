package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeServer(t *testing.T, wantCode string) (*httptest.Server, ed25519.PublicKey, *map[string]string) {
	t.Helper()
	spub, _, _ := ed25519.GenerateKey(nil)
	got := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/agent/enrol" || got["code"] != wantCode {
			w.WriteHeader(403)
			w.Write([]byte(`{"ok":false,"error":"That code is not valid."}`))
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "device_id": "dev_abc123", "server_key": base64.StdEncoding.EncodeToString(spub)})
	}))
	t.Cleanup(srv.Close)
	return srv, spub, &got
}

func TestEnrolSavesPinnedIdentityPrivately(t *testing.T) {
	srv, spub, got := fakeServer(t, "AAAA-BBBB-CCCC")
	dir := filepath.Join(t.TempDir(), "state")
	id, err := enrol(srv.URL, "AAAA-BBBB-CCCC", "lab pi", "100.1.1.1:5901", dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if id.Device != "dev_abc123" || (*got)["name"] != "lab pi" || (*got)["addr"] != "100.1.1.1:5901" {
		t.Fatalf("unexpected: %+v %+v", id, got)
	}
	if strings.Contains((*got)["pubkey"], id.Seed) || id.Seed == "" {
		t.Fatal("the private seed must never be sent")
	}
	st, _ := os.Stat(identityPath(dir))
	if st.Mode().Perm() != 0o600 && os.PathSeparator == '/' { // Windows uses access lists instead
		t.Fatalf("identity file mode %v", st.Mode().Perm())
	}
	back, err := loadIdentity(dir)
	if err != nil || string(back.serverKey()) != string(spub) {
		t.Fatalf("reload failed: %v", err)
	}
	// the key we sent is the public half of the key we stored
	sent, _ := base64.StdEncoding.DecodeString((*got)["pubkey"])
	if string(back.private().Public().(ed25519.PublicKey)) != string(sent) {
		t.Fatal("stored private key does not match the public key sent")
	}
}

func TestWrongCodeSavesNothing(t *testing.T) {
	srv, _, _ := fakeServer(t, "AAAA-BBBB-CCCC")
	dir := t.TempDir()
	if _, err := enrol(srv.URL, "ZZZZ-ZZZZ-ZZZZ", "x", "", dir, nil); err == nil || !strings.Contains(err.Error(), "not valid") {
		t.Fatalf("want a refusal, got %v", err)
	}
	if _, err := os.Stat(identityPath(dir)); err == nil {
		t.Fatal("identity file must not exist after a failed enrolment")
	}
}

func TestRefusesToOverwriteAnIdentity(t *testing.T) {
	srv, _, _ := fakeServer(t, "AAAA-BBBB-CCCC")
	dir := t.TempDir()
	if _, err := enrol(srv.URL, "AAAA-BBBB-CCCC", "x", "", dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := enrol(srv.URL, "AAAA-BBBB-CCCC", "x", "", dir, nil); err == nil || !strings.Contains(err.Error(), "already enrolled") {
		t.Fatalf("want already enrolled, got %v", err)
	}
}

func TestPlainHTTPOnlyToThisMachine(t *testing.T) {
	for _, s := range []string{"http://atlas.example.com:8443", "http://100.64.0.5:8443", "ftp://x", "not a url", "https://"} {
		if _, err := enrol(s, "c", "x", "", t.TempDir(), nil); err == nil {
			t.Errorf("%q should be refused", s)
		}
	}
}

func TestBadServerAnswerIsRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"ok":true,"device_id":"dev_x","server_key":"c2hvcnQ="}`))
	}))
	defer srv.Close()
	dir := t.TempDir()
	if _, err := enrol(srv.URL, "c", "x", "", dir, nil); err == nil {
		t.Fatal("a short server key must be refused")
	}
	if _, err := os.Stat(identityPath(dir)); err == nil {
		t.Fatal("nothing should be saved")
	}
}

func TestFingerprintMatchesTheServersFormat(t *testing.T) {
	k := make([]byte, 32)
	for i := range k {
		k[i] = 1
	}
	if got := fingerprint(k); got != "72cd:6e84:22c4:07fb" {
		t.Fatalf("got %s", got)
	}
}
