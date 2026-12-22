package main

import (
	"bufio"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// The test "server": a key pair the test agent pins, and a helper that signs grants like the real server does.
var srvPub, srvPriv, _ = ed25519.GenerateKey(nil)

func testIdentity() *Identity {
	return &Identity{Device: "dev_test", ServerKey: base64.StdEncoding.EncodeToString(srvPub)}
}

func grantFor(c Claims, key ed25519.PrivateKey) string {
	p, _ := json.Marshal(c)
	sig := ed25519.Sign(key, append([]byte(grantDomain), p...))
	return "MPG1." + base64.RawURLEncoding.EncodeToString(p) + "." + base64.RawURLEncoding.EncodeToString(sig)
}

var jtiN int

// tok returns a fresh valid grant for dev_test.
func tok() string {
	jtiN++
	now := time.Now().Unix()
	return grantFor(Claims{V: 1, Dev: "dev_test", Sub: "admin", Aud: "screen", JTI: fmt.Sprintf("j%d", jtiN), IAT: now, EXP: now + 60}, srvPriv)
}

func start(t *testing.T, scr Capturer, in Injector) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	replay := NewReplay()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveConn(c, func() (*Identity, error) { return testIdentity(), nil }, replay, scr, in, "test", t.TempDir())
		}
	}()
	return ln.Addr().String()
}

func dial(t *testing.T, addr, token string) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, preamble+token+"\n")
	r := bufio.NewReader(c)
	line, _ := r.ReadString('\n')
	return c, r, strings.TrimSpace(line)
}

func handshake(t *testing.T, c net.Conn, r *bufio.Reader) (w, h int) {
	t.Helper()
	ver := make([]byte, 12)
	io.ReadFull(r, ver)
	io.WriteString(c, "RFB 003.008\n")
	n, _ := r.ReadByte()
	types := make([]byte, n)
	io.ReadFull(r, types)
	c.Write([]byte{1})
	res := make([]byte, 4)
	io.ReadFull(r, res)
	if binary.BigEndian.Uint32(res) != 0 {
		t.Fatal("security result not OK")
	}
	c.Write([]byte{1})
	init := make([]byte, 24)
	if _, err := io.ReadFull(r, init); err != nil {
		t.Fatal(err)
	}
	nl := binary.BigEndian.Uint32(init[20:])
	io.ReadFull(r, make([]byte, nl))
	return int(binary.BigEndian.Uint16(init[0:])), int(binary.BigEndian.Uint16(init[2:]))
}

func request(c net.Conn, inc byte, x, y, w, h int) {
	b := []byte{3, inc, 0, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(b[2:], uint16(x))
	binary.BigEndian.PutUint16(b[4:], uint16(y))
	binary.BigEndian.PutUint16(b[6:], uint16(w))
	binary.BigEndian.PutUint16(b[8:], uint16(h))
	c.Write(b)
}

func TestGarbageGrantRejected(t *testing.T) {
	addr := start(t, &testScreen{W: 64, H: 32}, &recordingInput{})
	for _, g := range []string{"wrong", "MPG1.a.b", "MPG1..", "", strings.Repeat("A", 3000)} {
		if _, _, resp := dial(t, addr, g); resp != "ERR" {
			t.Fatalf("grant %.20q: got %q, want ERR", g, resp)
		}
	}
}

func TestMalformedPreambleRejected(t *testing.T) {
	addr := start(t, &testScreen{W: 64, H: 32}, &recordingInput{})
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "RFB 003.008\n")
	line, _ := bufio.NewReader(c).ReadString('\n')
	if strings.TrimSpace(line) != "ERR" {
		t.Fatalf("got %q", line)
	}
}

func TestFramebufferAndPixelFormat(t *testing.T) {
	addr := start(t, &testScreen{W: 64, H: 32}, &recordingInput{})
	c, r, resp := dial(t, addr, tok())
	if resp != "OK" {
		t.Fatal(resp)
	}
	w, h := handshake(t, c, r)
	if w != 64 || h != 32 {
		t.Fatalf("size %dx%d", w, h)
	}
	request(c, 0, 0, 0, 64, 32)
	hdr := make([]byte, 16)
	if _, err := io.ReadFull(r, hdr); err != nil {
		t.Fatal(err)
	}
	if hdr[0] != 0 || binary.BigEndian.Uint16(hdr[2:]) != 1 || int32(binary.BigEndian.Uint32(hdr[12:])) != encRaw {
		t.Fatalf("bad update header % x", hdr)
	}
	px := make([]byte, 64*32*4)
	io.ReadFull(r, px)
	// pixel (63,31) is red=63*255/64=251, green=31*255/32=247 in 0x00RRGGBB little endian
	i := (31*64 + 63) * 4
	if px[i+2] != 251 || px[i+1] != 247 {
		t.Fatalf("pixel bytes % x", px[i:i+4])
	}
}

func TestInputReachesInjector(t *testing.T) {
	in := &recordingInput{}
	addr := start(t, &testScreen{W: 64, H: 32}, in)
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	c.Write([]byte{5, 1, 0, 10, 0, 20})               // pointer: left button at 10,20
	c.Write([]byte{4, 1, 0, 0, 0, 0, 0, 0x61})        // key 'a' down
	c.Write([]byte{6, 0, 0, 0, 0, 0, 0, 2, 'h', 'i'}) // clipboard "hi"
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		in.mu.Lock()
		n := len(in.events)
		in.mu.Unlock()
		if n == 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	want := []string{"ptr 10,20 1", "key 97 down", "clip hi"}
	if len(in.events) != 3 {
		t.Fatalf("events %v", in.events)
	}
	for i := range want {
		if in.events[i] != want[i] {
			t.Fatalf("event %d: %q want %q", i, in.events[i], want[i])
		}
	}
}

type resizable struct{ s *testScreen }

func (r resizable) Frame() (Frame, error) { return r.s.Frame() }

func TestDesktopResize(t *testing.T) {
	scr := &testScreen{W: 64, H: 32}
	addr := start(t, resizable{scr}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	enc := []byte{2, 0, 0, 1, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(enc[4:], uint32(0xFFFFFF21)) // -223
	c.Write(enc)
	scr.mu.Lock()
	scr.W, scr.H = 80, 40
	scr.mu.Unlock()
	request(c, 0, 0, 0, 64, 32)
	hdr := make([]byte, 16)
	if _, err := io.ReadFull(r, hdr); err != nil {
		t.Fatal(err)
	}
	if int32(binary.BigEndian.Uint32(hdr[12:])) != encDesktopSize || binary.BigEndian.Uint16(hdr[8:]) != 80 || binary.BigEndian.Uint16(hdr[10:]) != 40 {
		t.Fatalf("bad resize header % x", hdr)
	}
}

func TestIncrementalWaitsForChange(t *testing.T) {
	// a static screen: after the first full update, an incremental request gets no reply
	addr := start(t, staticScreen{}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	request(c, 0, 0, 0, 8, 8)
	io.ReadFull(r, make([]byte, 16+8*8*4))
	request(c, 1, 0, 0, 8, 8)
	c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if n, _ := r.Read(make([]byte, 1)); n != 0 {
		t.Fatal("unexpected update for unchanged screen")
	}
}

type staticScreen struct{}

func (staticScreen) Frame() (Frame, error) {
	return Frame{W: 8, H: 8, Pix: make([]byte, 8*8*4)}, nil
}

func okResp(t *testing.T, g string) string {
	t.Helper()
	addr := start(t, &testScreen{W: 64, H: 32}, &recordingInput{})
	_, _, resp := dial(t, addr, g)
	return resp
}

func claims(mod func(*Claims)) Claims {
	jtiN++
	now := time.Now().Unix()
	c := Claims{V: 1, Dev: "dev_test", Sub: "admin", Aud: "screen", JTI: fmt.Sprintf("c%d", jtiN), IAT: now, EXP: now + 60}
	mod(&c)
	return c
}

func TestValidGrantAccepted(t *testing.T) {
	if r := okResp(t, tok()); r != "OK" {
		t.Fatalf("got %q", r)
	}
}

func TestGrantChecks(t *testing.T) {
	now := time.Now().Unix()
	_, otherKey, _ := ed25519.GenerateKey(nil)
	cases := map[string]string{
		"signed by another key": grantFor(claims(func(c *Claims) {}), otherKey),
		"for another device":    grantFor(claims(func(c *Claims) { c.Dev = "dev_other" }), srvPriv),
		"expired":               grantFor(claims(func(c *Claims) { c.IAT, c.EXP = now-200, now-100 }), srvPriv),
		"not yet valid":         grantFor(claims(func(c *Claims) { c.IAT, c.EXP = now+600, now+660 }), srvPriv),
		"too long lived":        grantFor(claims(func(c *Claims) { c.EXP = now + 3600 }), srvPriv),
		"wrong audience":        grantFor(claims(func(c *Claims) { c.Aud = "files" }), srvPriv),
		"wrong version":         grantFor(claims(func(c *Claims) { c.V = 2 }), srvPriv),
		"no subject":            grantFor(claims(func(c *Claims) { c.Sub = "" }), srvPriv),
		"no id":                 grantFor(claims(func(c *Claims) { c.JTI = "" }), srvPriv),
		"ends before it starts": grantFor(claims(func(c *Claims) { c.EXP = c.IAT - 1 }), srvPriv),
	}
	for name, g := range cases {
		if r := okResp(t, g); r != "ERR" {
			t.Errorf("%s: got %q, want ERR", name, r)
		}
	}
}

func TestTamperedPayloadRejected(t *testing.T) {
	g := tok()
	parts := strings.Split(g, ".")
	p, _ := base64.RawURLEncoding.DecodeString(parts[1])
	p = []byte(strings.Replace(string(p), "admin", "root!", 1))
	parts[1] = base64.RawURLEncoding.EncodeToString(p)
	if r := okResp(t, strings.Join(parts, ".")); r != "ERR" {
		t.Fatalf("got %q", r)
	}
}

func TestGrantWorksOnlyOnce(t *testing.T) {
	addr := start(t, &testScreen{W: 64, H: 32}, &recordingInput{})
	g := tok()
	if _, _, r := dial(t, addr, g); r != "OK" {
		t.Fatalf("first use: %q", r)
	}
	if _, _, r := dial(t, addr, g); r != "ERR" {
		t.Fatalf("replay: %q, want ERR", r)
	}
}

func TestSmallClockSkewIsTolerated(t *testing.T) {
	now := time.Now().Unix()
	if r := okResp(t, grantFor(claims(func(c *Claims) { c.IAT, c.EXP = now+10, now+70 }), srvPriv)); r != "OK" {
		t.Fatalf("got %q", r)
	}
}

func TestRemovingTheIdentityStopsEverything(t *testing.T) {
	var id *Identity = testIdentity()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	replay := NewReplay()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveConn(c, func() (*Identity, error) {
				if id == nil {
					return nil, errAuth
				}
				return id, nil
			}, replay, &testScreen{W: 64, H: 32}, &recordingInput{}, "t", "")
		}
	}()
	if _, _, r := dial(t, ln.Addr().String(), tok()); r != "OK" {
		t.Fatalf("before: %q", r)
	}
	id = nil // what `unenrol` does to the file
	if _, _, r := dial(t, ln.Addr().String(), tok()); r != "ERR" {
		t.Fatalf("after: %q, want ERR", r)
	}
}

func TestAnOpenAndCloseProbeIsNotLoggedAsAFailedLogin(t *testing.T) {
	var buf strings.Builder
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	a, b := net.Pipe()
	done := make(chan struct{})
	go func() { serveConn(b, nil, NewReplay(), nil, nil, "x", ""); close(done) }()
	a.Close()
	<-done
	// other tests' connections may log into the same logger, so look only for a rejected login
	if strings.Contains(buf.String(), "rejected") {
		t.Errorf("a probe was logged as a failed login: %q", buf.String())
	}
}

type cursorlessScreen struct{ staticScreen }

func (cursorlessScreen) LocalCursor() bool { return true }

func setEncodings(c net.Conn, encs ...int32) {
	b := []byte{2, 0, 0, 0}
	binary.BigEndian.PutUint16(b[2:], uint16(len(encs)))
	for _, e := range encs {
		b = binary.BigEndian.AppendUint32(b, uint32(e))
	}
	c.Write(b)
}

func TestACursorShapeIsSentOnceToAClientThatAsksForOne(t *testing.T) {
	addr := start(t, cursorlessScreen{}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, 0, -239)
	request(c, 0, 0, 0, 8, 8)
	head := make([]byte, 4)
	io.ReadFull(r, head)
	if head[0] != 0 || binary.BigEndian.Uint16(head[2:]) != 2 {
		t.Fatalf("want a framebuffer update of 2 rectangles, got %v", head)
	}
	io.ReadFull(r, make([]byte, 12+8*8*4)) // the screen rectangle
	rh := make([]byte, 12)
	io.ReadFull(r, rh)
	w, h := int(binary.BigEndian.Uint16(rh[4:])), int(binary.BigEndian.Uint16(rh[6:]))
	if int32(binary.BigEndian.Uint32(rh[8:])) != -239 || w != len(arrowShape[0]) || h != len(arrowShape) {
		t.Fatalf("bad cursor rectangle header %v", rh)
	}
	io.ReadFull(r, make([]byte, w*h*4+((w+7)/8)*h))
	// the next request for an unchanged screen gets nothing: the shape is not repeated
	request(c, 1, 0, 0, 8, 8)
	c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if n, _ := r.Read(make([]byte, 1)); n != 0 {
		t.Fatal("the cursor shape was sent again")
	}
}

func TestNoCursorShapeForAClientThatDidNotAsk(t *testing.T) {
	addr := start(t, cursorlessScreen{}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, 0)
	request(c, 0, 0, 0, 8, 8)
	head := make([]byte, 4)
	io.ReadFull(r, head)
	if binary.BigEndian.Uint16(head[2:]) != 1 {
		t.Fatalf("want 1 rectangle, got %d", binary.BigEndian.Uint16(head[2:]))
	}
}

func TestOtherBackendsNeverGetACursorShape(t *testing.T) {
	addr := start(t, staticScreen{}, &recordingInput{}) // its frames are assumed to carry their own pointer
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, 0, -239)
	request(c, 0, 0, 0, 8, 8)
	head := make([]byte, 4)
	io.ReadFull(r, head)
	if binary.BigEndian.Uint16(head[2:]) != 1 {
		t.Fatalf("want 1 rectangle, got %d", binary.BigEndian.Uint16(head[2:]))
	}
}
