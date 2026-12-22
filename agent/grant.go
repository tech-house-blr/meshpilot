package main

import (
	"bufio"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
)

// Every connection starts with one line, "MPAGENT2 <grant>\n". A grant is made by the server for one
// device, one person and about a minute:
//
//	MPG1.<base64url payload>.<base64url signature>
//
// The signature is Ed25519 over "meshpilot-grant-v1\n" + payload, made with the server key this agent
// pinned when it enrolled. The agent answers "OK\n" and RFB begins, or "ERR\n" and closes.
const (
	preamble    = "MPAGENT2 "
	grantDomain = "meshpilot-grant-v1\n"
	maxLifetime = 120 * time.Second // device-side cap: a longer grant is refused even if the server signed it
	skew        = 30 * time.Second
	maxReplay   = 4096
)

var errAuth = errors.New("authentication failed")

// Claims is the signed payload of a grant.
type Claims struct {
	V   int    `json:"v"`
	Dev string `json:"dev"` // the device this grant is for
	Sub string `json:"sub"` // who asked
	Aud string `json:"aud"` // what for ("screen")
	JTI string `json:"jti"` // unique ID, accepted once
	IAT int64  `json:"iat"`
	EXP int64  `json:"exp"`
}

// Replay remembers the IDs of grants already used until they would have expired anyway. It lives in
// memory: after an agent restart a grant captured earlier could be used again for the rest of its life
// (at most maxLifetime).
type Replay struct {
	mu   sync.Mutex
	seen map[string]int64
}

func NewReplay() *Replay { return &Replay{seen: map[string]int64{}} }

func (r *Replay) use(jti string, exp int64, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, e := range r.seen {
		if e < now.Unix()-int64(skew/time.Second) {
			delete(r.seen, k)
		}
	}
	if _, dup := r.seen[jti]; dup || len(r.seen) >= maxReplay {
		return false
	}
	r.seen[jti] = exp
	return true
}

// verifyGrant checks a grant against this agent's identity. It does not consume the grant; see Replay.
func verifyGrant(grant string, id *Identity, now time.Time, auds ...string) (*Claims, error) {
	if len(auds) == 0 {
		auds = []string{"screen"}
	}
	parts := strings.Split(grant, ".")
	if len(parts) != 3 || parts[0] != "MPG1" {
		return nil, errAuth
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(parts[1])
	sig, err2 := base64.RawURLEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil || len(sig) != ed25519.SignatureSize {
		return nil, errAuth
	}
	pub := id.serverKey()
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, append([]byte(grantDomain), payload...), sig) {
		return nil, errAuth
	}
	var c Claims
	if json.Unmarshal(payload, &c) != nil || c.V != 1 || !slices.Contains(auds, c.Aud) || c.Dev != id.Device || c.Sub == "" || c.JTI == "" {
		return nil, errAuth
	}
	iat, exp := time.Unix(c.IAT, 0), time.Unix(c.EXP, 0)
	if iat.After(now.Add(skew)) || !exp.After(now) || exp.Sub(iat) > maxLifetime || !exp.After(iat) {
		return nil, errAuth
	}
	return &c, nil
}

// checkPreamble reads the first line and lets the connection continue only for a valid, unused grant.
func checkPreamble(r *bufio.Reader, w io.Writer, load func() (*Identity, error), replay *Replay, limit time.Duration, setDeadline func(time.Time)) (*Claims, error) {
	setDeadline(time.Now().Add(limit))
	defer setDeadline(time.Time{})
	line, err := r.ReadString('\n')
	reject := func() (*Claims, error) { io.WriteString(w, "ERR\n"); return nil, errAuth }
	if err != nil || len(line) > 2048 {
		return reject()
	}
	prefix, auds := preamble, []string{"screen"}
	if strings.HasPrefix(line, controlPreamble) {
		prefix, auds = controlPreamble, []string{"info", "update"}
	}
	if !strings.HasPrefix(line, prefix) {
		return reject()
	}
	id, err := load() // read each time, so removing the identity (unenrol) takes effect at once
	if err != nil {
		return reject()
	}
	now := time.Now()
	c, err := verifyGrant(strings.TrimSpace(strings.TrimPrefix(line, prefix)), id, now, auds...)
	if err != nil || !replay.use(c.JTI, c.EXP, now) {
		return reject()
	}
	_, err = io.WriteString(w, "OK\n")
	return c, err
}
