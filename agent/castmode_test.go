package main

import (
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeStream struct {
	pk   chan []byte
	mu   sync.Mutex
	err  error
	done bool
}

func (f *fakeStream) Packets() <-chan []byte { return f.pk }
func (f *fakeStream) Err() error             { f.mu.Lock(); defer f.mu.Unlock(); return f.err }
func (f *fakeStream) Close()                 { f.mu.Lock(); f.done = true; f.mu.Unlock() }

// castScreen is a test screen that can also hand out a fake live video.
type castScreen struct {
	*testScreen
	st  *fakeStream
	err error
}

func (c *castScreen) StartCast(w, h int) (castStream, error) {
	if c.err != nil {
		return nil, c.err
	}
	return c.st, nil
}

func withCast(t *testing.T, ok bool) {
	u, h := castUsable, h264Usable
	castUsable = func() bool { return ok }
	h264Usable = func() bool { return false } // so a fallback is plain pixels, whatever this machine has installed
	t.Cleanup(func() { castUsable, h264Usable = u, h })
}

var (
	idrPic = []byte{0, 0, 0, 1, 0x67, 1, 0, 0, 0, 1, 0x65, 9}
	pPic   = []byte{0, 0, 0, 1, 0x41, 5}
)

func TestHasIDR(t *testing.T) {
	if !hasIDR(idrPic) || hasIDR(pPic) || hasIDR(nil) || hasIDR([]byte{0, 0, 1}) {
		t.Fatal("hasIDR wrong")
	}
}

func TestLiveVideoIsPushedWithoutRequestsAndStartsOnAKeyframe(t *testing.T) {
	withCast(t, true)
	st := &fakeStream{pk: make(chan []byte, 8)}
	st.pk <- pPic // a stray delta before the first keyframe must be skipped
	st.pk <- idrPic
	st.pk <- pPic
	addr := start(t, &castScreen{testScreen: &testScreen{W: 64, H: 32}, st: st}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, encH264, 0)
	enc, body := readUpdate(t, r)
	if enc != encH264 || binary.BigEndian.Uint32(body[4:]) != 1 || string(body[8:]) != string(idrPic) {
		t.Fatalf("first live picture wrong: enc %d flags %d", enc, binary.BigEndian.Uint32(body[4:]))
	}
	enc, body = readUpdate(t, r)
	if enc != encH264 || binary.BigEndian.Uint32(body[4:]) != 0 || string(body[8:]) != string(pPic) {
		t.Fatalf("second live picture wrong: enc %d", enc)
	}
}

func TestNoLiveVideoUnlessAsked(t *testing.T) {
	withCast(t, true)
	st := &fakeStream{pk: make(chan []byte, 2)}
	st.pk <- idrPic
	addr := start(t, &castScreen{testScreen: &testScreen{W: 64, H: 32}, st: st}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, 0)
	request(c, 0, 0, 0, 64, 32)
	if enc, _ := readUpdate(t, r); enc != encRaw {
		t.Fatalf("got encoding %d, want raw", enc)
	}
}

func TestNoLiveVideoWhenTheMachineCannotCast(t *testing.T) {
	withCast(t, false)
	st := &fakeStream{pk: make(chan []byte, 2)}
	st.pk <- idrPic
	addr := start(t, &castScreen{testScreen: &testScreen{W: 64, H: 32}, st: st}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, encH264, 0)
	request(c, 0, 0, 0, 64, 32)
	if enc, _ := readUpdate(t, r); enc != encRaw {
		t.Fatalf("got encoding %d, want raw", enc)
	}
}

func TestACastThatCannotStartFallsBackToPlainPixels(t *testing.T) {
	withCast(t, true)
	addr := start(t, &castScreen{testScreen: &testScreen{W: 64, H: 32}, err: errors.New("no")}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, encH264, 0)
	request(c, 0, 0, 0, 64, 32)
	if enc, _ := readUpdate(t, r); enc != encRaw {
		t.Fatalf("got encoding %d, want raw", enc)
	}
}

func TestACastThatEndsFallsBackToPlainPixels(t *testing.T) {
	withCast(t, true)
	st := &fakeStream{pk: make(chan []byte, 4), err: errors.New("helper died")}
	st.pk <- idrPic
	addr := start(t, &castScreen{testScreen: &testScreen{W: 64, H: 32}, st: st}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, encH264, 0)
	if enc, _ := readUpdate(t, r); enc != encH264 {
		t.Fatalf("want live video first, got %d", enc)
	}
	close(st.pk)
	request(c, 0, 0, 0, 64, 32)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if enc, _ := readUpdate(t, r); enc == encRaw {
			return
		}
	}
	t.Fatal("never fell back to plain pixels")
}

func TestASlowClientSkipsToTheNextKeyframe(t *testing.T) {
	withCast(t, true)
	st := &fakeStream{pk: make(chan []byte, 200)}
	for i := 0; i < 100; i++ {
		st.pk <- pPic
	}
	st.pk <- idrPic
	st.pk <- pPic
	// the stream starts with 100 queued deltas and no keyframe: only the keyframe and what follows may be sent
	addr := start(t, &castScreen{testScreen: &testScreen{W: 64, H: 32}, st: st}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, encH264, 0)
	_, body := readUpdate(t, r)
	if string(body[8:]) != string(idrPic) || binary.BigEndian.Uint32(body[4:]) != 1 {
		t.Fatal("did not resume from the keyframe")
	}
}

func (c *castScreen) LocalCursor() bool { return true }

func TestLiveVideoCarriesTheRealPointerSoTheClientDrawsNone(t *testing.T) {
	withCast(t, true)
	st := &fakeStream{pk: make(chan []byte, 4), err: errors.New("helper died")}
	st.pk <- idrPic
	addr := start(t, &castScreen{testScreen: &testScreen{W: 64, H: 32}, st: st}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, encH264, encCursor, 0)
	head := make([]byte, 4)
	io.ReadFull(r, head)
	if binary.BigEndian.Uint16(head[2:]) != 2 {
		t.Fatalf("want a video rectangle and a cursor rectangle, got %d rectangles", binary.BigEndian.Uint16(head[2:]))
	}
	rh := make([]byte, 12)
	io.ReadFull(r, rh)
	hd := make([]byte, 8)
	io.ReadFull(r, hd)
	io.ReadFull(r, make([]byte, binary.BigEndian.Uint32(hd)))
	cur := make([]byte, 12)
	io.ReadFull(r, cur)
	if w, h, e := binary.BigEndian.Uint16(cur[4:]), binary.BigEndian.Uint16(cur[6:]), int32(binary.BigEndian.Uint32(cur[8:])); e != encCursor || w != 0 || h != 0 {
		t.Fatalf("cursor rectangle: %dx%d encoding %d, want an empty cursor", w, h, e)
	}
	// when the live video ends the plain screen mode takes over and the arrow comes back
	close(st.pk)
	request(c, 0, 0, 0, 64, 32)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		io.ReadFull(r, head)
		n := int(binary.BigEndian.Uint16(head[2:]))
		sawArrow := false
		for i := 0; i < n; i++ {
			io.ReadFull(r, rh)
			e := int32(binary.BigEndian.Uint32(rh[8:]))
			w, h := int(binary.BigEndian.Uint16(rh[4:])), int(binary.BigEndian.Uint16(rh[6:]))
			switch e {
			case encRaw:
				io.ReadFull(r, make([]byte, w*h*4))
			case encCursor:
				io.ReadFull(r, make([]byte, w*h*4+((w+7)/8)*h))
				sawArrow = w > 0
			}
		}
		if sawArrow {
			return
		}
	}
	t.Fatal("the arrow never came back after the live video ended")
}

func TestCastInstallByDistro(t *testing.T) {
	for release, want := range map[string]string{
		"ID=kali\nID_LIKE=debian\n":  "apt install",
		"ID=cachyos\nID_LIKE=arch\n": "pacman -S",
		"ID=\"fedora\"\n":            "dnf install",
		"ID=gentoo\n":                "",
	} {
		got := castInstall(release)
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("castInstall(%q) = %q, want %q", release, got, want)
		}
	}
}
