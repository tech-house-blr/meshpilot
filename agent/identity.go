package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// Identity is what an enrolled agent keeps on disk: its own private key, the ID the server gave it, and
// the server's public key, which it pins. The file is private to the user (mode 0600, or an access list on Windows).
type Identity struct {
	Device    string `json:"device"`
	Server    string `json:"server"`
	ServerKey string `json:"server_key"` // base64 of the server's raw Ed25519 public key
	Seed      string `json:"seed"`       // base64 of this agent's Ed25519 private key seed
	Name      string `json:"name"`
	Enrolled  int64  `json:"enrolled"`
}

func (id *Identity) private() ed25519.PrivateKey {
	seed, _ := base64.StdEncoding.DecodeString(id.Seed)
	return ed25519.NewKeyFromSeed(seed)
}

func (id *Identity) serverKey() ed25519.PublicKey {
	k, _ := base64.StdEncoding.DecodeString(id.ServerKey)
	return ed25519.PublicKey(k)
}

// fingerprint is the short form a person can compare with the one the server shows.
func fingerprint(pub []byte) string {
	h := sha256.Sum256(pub)
	s := hex.EncodeToString(h[:])[:16]
	return s[0:4] + ":" + s[4:8] + ":" + s[8:12] + ":" + s[12:16]
}

func defaultStateDir() string {
	if d, err := stateRoot(); err == nil {
		return filepath.Join(d, "meshpilot-agent")
	}
	return ".meshpilot-agent"
}

func identityPath(dir string) string { return filepath.Join(dir, "identity.json") }

func loadIdentity(dir string) (*Identity, error) {
	b, err := os.ReadFile(identityPath(dir))
	if err != nil {
		return nil, err
	}
	var id Identity
	if err := json.Unmarshal(b, &id); err != nil {
		return nil, err
	}
	if id.Device == "" || len(id.serverKey()) != ed25519.PublicKeySize || len(id.private()) != ed25519.PrivateKeySize {
		return nil, errors.New("identity file is incomplete")
	}
	return &id, nil
}

func saveIdentity(dir string, id *Identity) error {
	_, statErr := os.Stat(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Only lock down a folder that is the agent's own, not an existing one someone pointed --state at.
	if os.IsNotExist(statErr) || dir == defaultStateDir() {
		if err := restrictDir(dir); err != nil {
			return err
		}
	}
	b, _ := json.MarshalIndent(id, "", "  ")
	tmp, err := os.CreateTemp(dir, ".identity.")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := restrictFile(tmp); err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), identityPath(dir))
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// enrol redeems a one-time code. It makes a new key pair, sends only the public key, pins the server's
// key from the answer and saves the identity. It refuses to overwrite an existing identity, and refuses
// plain http except to this machine, because the answer carries the key we will trust from then on.
func enrol(server, code, name, addr, dir string, client *http.Client) (*Identity, error) {
	if _, err := os.Stat(identityPath(dir)); err == nil {
		return nil, fmt.Errorf("already enrolled (%s exists); remove it first to enrol again", identityPath(dir))
	}
	u, err := url.Parse(server)
	if err != nil || u.Host == "" {
		return nil, errors.New("--server must be a full URL such as https://host:8443")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Hostname())) {
		return nil, errors.New("--server must use https")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]string{
		"code": code, "pubkey": base64.StdEncoding.EncodeToString(pub), "name": name, "os": runtime.GOOS, "addr": addr,
	})
	req, _ := http.NewRequest("POST", u.String()+"/api/agent/enrol", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var out struct {
		OK        bool   `json:"ok"`
		Error     string `json:"error"`
		Device    string `json:"device_id"`
		ServerKey string `json:"server_key"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("unexpected answer from the server (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode != 200 || !out.OK {
		if out.Error == "" {
			out.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return nil, errors.New(out.Error)
	}
	sk, err := base64.StdEncoding.DecodeString(out.ServerKey)
	if err != nil || len(sk) != ed25519.PublicKeySize || out.Device == "" {
		return nil, errors.New("the server's answer was not valid")
	}
	id := &Identity{Device: out.Device, Server: u.String(), ServerKey: out.ServerKey, Seed: base64.StdEncoding.EncodeToString(priv.Seed()), Name: name, Enrolled: time.Now().Unix()}
	if err := saveIdentity(dir, id); err != nil {
		return nil, err
	}
	return id, nil
}
