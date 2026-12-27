package main

import (
	"bytes"
	"encoding/binary"
	"io"
	"slices"
	"sync"
	"testing"
)

func TestAWideScreenIsCutForTheHardwareEncoder(t *testing.T) {
	for _, c := range []struct {
		kind string
		w, h int
		want []int
	}{
		{"nvenc", 4480, 1440, []int{2240, 2240}},
		{"nvenc", 3840, 2160, []int{3840}},
		{"nvenc", 8960, 1440, []int{2976, 2976, 3008}},
		{"x264", 4480, 1440, []int{4480}},
		{"nvenc", 4480, 5000, []int{4480}},
	} {
		if got := splitWidth(c.kind, c.w, c.h); !slices.Equal(got, c.want) {
			t.Errorf("%s %dx%d: got %v, want %v", c.kind, c.w, c.h, got, c.want)
		}
	}
}

func TestPicturesAreReadWholeFromFLV(t *testing.T) {
	tag := func(typ byte, data ...byte) []byte {
		b := []byte{typ, 0, 0, byte(len(data)), 0, 0, 0, 0, 0, 0, 0}
		return append(append(b, data...), 0, 0, 0, 0)
	}
	in := append([]byte("FLV\x01\x01\x00\x00\x00\x09"), 0, 0, 0, 0)
	in = append(in, tag(18, 1, 2, 3)...)            // metadata
	in = append(in, tag(9, 0x17, 0, 0, 0, 0, 1)...) // codec headers
	in = append(in, tag(9, 0x17, 1, 0, 0, 0, 0, 0, 0, 2, 0x67, 9, 0, 0, 0, 2, 0x65, 8)...)
	var got [][]byte
	readFLV(bytes.NewReader(in), func(p []byte) { got = append(got, p) })
	want := []byte{0, 0, 0, 1, 0x67, 9, 0, 0, 0, 1, 0x65, 8}
	if len(got) != 1 || !bytes.Equal(got[0], want) {
		t.Fatalf("%v", got)
	}
	if annexB([]byte{0, 0, 0, 9, 1}) != nil {
		t.Fatal("a length past the end must be refused")
	}
}

func TestPointerShapeFromRenders(t *testing.T) {
	// Three pixels in a row: opaque red, clear, and one that inverts what is under it.
	black := []byte{0, 0, 255, 0, 0, 0, 0, 0, 255, 255, 255, 0}
	white := []byte{0, 0, 255, 0, 255, 255, 255, 0, 0, 0, 0, 0}
	c := shapeFromRenders(black, white, 3, 1, 1, 0)
	if c.W != 5 || c.H != 3 || c.HotX != 2 || c.HotY != 1 {
		t.Fatalf("%dx%d hot %d,%d", c.W, c.H, c.HotX, c.HotY)
	}
	at := func(x, y int) []byte { return c.Pix[(y*c.W+x)*4:][:4] }
	for _, p := range []struct {
		x, y int
		want []byte
	}{
		{1, 1, []byte{255, 0, 0, 255}},     // red
		{3, 1, []byte{0, 0, 0, 255}},       // inverted: drawn black
		{4, 1, []byte{255, 255, 255, 255}}, // with a white edge
		{3, 0, []byte{255, 255, 255, 255}},
		{0, 0, []byte{0, 0, 0, 0}},
	} {
		if !bytes.Equal(at(p.x, p.y), p.want) {
			t.Errorf("%d,%d: got %v, want %v", p.x, p.y, at(p.x, p.y), p.want)
		}
	}
}

type shapedScreen struct {
	*testScreen
	mu    sync.Mutex
	pix   []byte
	shape *cursorShape
}

func (s *shapedScreen) Frame() (Frame, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Frame{W: s.W, H: s.H, Pix: slices.Clone(s.pix)}, nil
}
func (s *shapedScreen) LocalCursor() bool { return true }
func (s *shapedScreen) Paced()            {}
func (s *shapedScreen) Cursor() *cursorShape {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shape
}
func (s *shapedScreen) change(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

type readRect struct {
	x, y, w, h int
	enc        int32
}

func readRects(t *testing.T, r io.Reader) []readRect {
	t.Helper()
	head := make([]byte, 4)
	if _, err := io.ReadFull(r, head); err != nil {
		t.Fatal(err)
	}
	var out []readRect
	for range binary.BigEndian.Uint16(head[2:]) {
		rh := make([]byte, 12)
		io.ReadFull(r, rh)
		u := func(i int) int { return int(binary.BigEndian.Uint16(rh[i:])) }
		q := readRect{u(0), u(2), u(4), u(6), int32(binary.BigEndian.Uint32(rh[8:]))}
		switch q.enc {
		case encH264:
			hd := make([]byte, 8)
			io.ReadFull(r, hd)
			io.CopyN(io.Discard, r, int64(binary.BigEndian.Uint32(hd)))
		case encCursor:
			io.CopyN(io.Discard, r, int64(q.w*q.h*4+(q.w+7)/8*q.h))
		}
		out = append(out, q)
	}
	return out
}

func TestOnlyChangedStripsAndANewPointerAreSent(t *testing.T) {
	withFakeVideo(t, &fakeEnc{})
	newH264 = func(int, int) (frameEncoder, error) { return &fakeEnc{}, nil }
	strips := h264Strips
	h264Strips = func(int, int) []int { return []int{32, 32} }
	t.Cleanup(func() { h264Strips = strips })
	scr := &shapedScreen{testScreen: &testScreen{W: 64, H: 16}, pix: make([]byte, 64*16*4), shape: arrowCursor}
	addr := start(t, scr, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, encH264, encCursor)
	request(c, 0, 0, 0, 64, 16)
	arrow := readRect{0, 0, arrowCursor.W, arrowCursor.H, encCursor}
	if got, want := readRects(t, r), []readRect{{0, 0, 32, 16, encH264}, {32, 0, 32, 16, encH264}, arrow}; !slices.Equal(got, want) {
		t.Fatalf("first update: %v", got)
	}
	request(c, 1, 0, 0, 64, 16)
	scr.change(func() { scr.pix[40*4] = 9 })
	if got := readRects(t, r); !slices.Equal(got, []readRect{{32, 0, 32, 16, encH264}}) {
		t.Fatalf("only the right strip changed: %v", got)
	}
	request(c, 1, 0, 0, 64, 16)
	scr.change(func() { scr.shape = &cursorShape{W: 3, H: 5, HotX: 1, HotY: 2, Pix: make([]byte, 60)} })
	if got := readRects(t, r); !slices.Equal(got, []readRect{{1, 2, 3, 5, encCursor}}) {
		t.Fatalf("new pointer on a still screen: %v", got)
	}
	request(c, 1, 0, 0, 64, 16)
	scr.change(func() { scr.shape = &cursorShape{} })
	if got := readRects(t, r); !slices.Equal(got, []readRect{{0, 0, 0, 0, encCursor}}) {
		t.Fatalf("hidden pointer: %v", got)
	}
}
