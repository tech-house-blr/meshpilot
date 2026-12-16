package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os/exec"
	"testing"
	"time"
)

type fakeEnc struct {
	n    int
	fail bool
}

func (f *fakeEnc) Encode([]byte) ([]byte, error) {
	f.n++
	if f.fail {
		return nil, errors.New("boom")
	}
	return []byte{0, 0, 0, 1, 0x65, byte(f.n)}, nil
}
func (f *fakeEnc) Close() {}

// withFakeVideo makes every machine "able" to encode, using fake, and restores the real thing afterwards.
func withFakeVideo(t *testing.T, fake *fakeEnc) {
	u, n := h264Usable, newH264
	h264Usable = func() bool { return true }
	newH264 = func(w, h int) (frameEncoder, error) { return fake, nil }
	t.Cleanup(func() { h264Usable, newH264 = u, n })
}

// readUpdate reads one framebuffer update and returns the encoding and body of its first rectangle.
func readUpdate(t *testing.T, r io.Reader) (enc int32, body []byte) {
	t.Helper()
	head := make([]byte, 4)
	if _, err := io.ReadFull(r, head); err != nil {
		t.Fatal(err)
	}
	rh := make([]byte, 12)
	io.ReadFull(r, rh)
	enc = int32(binary.BigEndian.Uint32(rh[8:]))
	w, h := int(binary.BigEndian.Uint16(rh[4:])), int(binary.BigEndian.Uint16(rh[6:]))
	switch enc {
	case encH264:
		hd := make([]byte, 8)
		io.ReadFull(r, hd)
		body = make([]byte, 8+binary.BigEndian.Uint32(hd))
		copy(body, hd)
		io.ReadFull(r, body[8:])
	case encRaw:
		body = make([]byte, w*h*4)
		io.ReadFull(r, body)
	}
	return
}

func TestAClientThatAsksForH264GetsVideo(t *testing.T) {
	fake := &fakeEnc{}
	withFakeVideo(t, fake)
	addr := start(t, &testScreen{W: 64, H: 32}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, encH264, 0)
	request(c, 0, 0, 0, 64, 32)
	enc, body := readUpdate(t, r)
	if enc != encH264 {
		t.Fatalf("want H.264, got encoding %d", enc)
	}
	if n, flags := binary.BigEndian.Uint32(body), binary.BigEndian.Uint32(body[4:]); int(n) != len(body)-8 || flags != 1 {
		t.Fatalf("first picture: length %d, flags %d; want its own length and the new-stream flag", n, flags)
	}
}

func TestLaterPicturesDoNotRestartTheStream(t *testing.T) {
	fake := &fakeEnc{}
	withFakeVideo(t, fake)
	scr := &testScreen{W: 64, H: 32}
	addr := start(t, scr, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, encH264)
	request(c, 0, 0, 0, 64, 32)
	readUpdate(t, r)
	// a non-incremental request always gets a picture, so the test does not depend on the screen changing
	request(c, 0, 0, 0, 64, 32)
	_, body := readUpdate(t, r)
	if flags := binary.BigEndian.Uint32(body[4:]); flags != 0 {
		t.Fatalf("second picture has flags %d, want 0", flags)
	}
	if fake.n != 2 {
		t.Fatalf("encoder ran %d times, want 2", fake.n)
	}
}

func TestAFailingEncoderFallsBackToPlainPixels(t *testing.T) {
	withFakeVideo(t, &fakeEnc{fail: true})
	addr := start(t, &testScreen{W: 64, H: 32}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, encH264, 0)
	request(c, 0, 0, 0, 64, 32)
	enc, _ := readUpdate(t, r)
	if enc != encRaw {
		t.Fatalf("want a plain-pixel update after the encoder failed, got encoding %d", enc)
	}
}

func TestNoVideoUnlessTheClientAsks(t *testing.T) {
	withFakeVideo(t, &fakeEnc{})
	addr := start(t, &testScreen{W: 64, H: 32}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, 0)
	request(c, 0, 0, 0, 64, 32)
	if enc, _ := readUpdate(t, r); enc != encRaw {
		t.Fatalf("got encoding %d, want raw", enc)
	}
}

func TestNoVideoWhenThisMachineCannotEncode(t *testing.T) {
	u := h264Usable
	h264Usable = func() bool { return false }
	t.Cleanup(func() { h264Usable = u })
	addr := start(t, &testScreen{W: 64, H: 32}, &recordingInput{})
	c, r, _ := dial(t, addr, tok())
	handshake(t, c, r)
	setEncodings(c, encH264, 0)
	request(c, 0, 0, 0, 64, 32)
	if enc, _ := readUpdate(t, r); enc != encRaw {
		t.Fatalf("got encoding %d, want raw", enc)
	}
}

func TestHasSlice(t *testing.T) {
	sps := []byte{0, 0, 0, 1, 0x67, 1, 2}
	idr := []byte{0, 0, 0, 1, 0x65, 9}
	p := []byte{0, 0, 1, 0x41, 9}
	for _, c := range []struct {
		name string
		in   []byte
		want bool
	}{
		{"empty", nil, false},
		{"headers only", sps, false},
		{"a cut-off start code", append(append([]byte{}, sps...), 0, 0, 1), false},
		{"keyframe", append(append([]byte{}, sps...), idr...), true},
		{"delta frame, short start code", p, true},
	} {
		if got := hasSlice(c.in); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// Runs the real encoder when ffmpeg is installed: the first picture must be a keyframe with its headers,
// and a changed screen must give a smaller follow-up picture.
func TestRealFFmpegMakesAKeyframeThenSmallerPictures(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}
	e, err := startFFmpeg("x264", 320, 200)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	frame := make([]byte, 320*200*4)
	for i := range frame {
		frame[i] = byte(i * 7)
	}
	first, err := e.Encode(frame)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(first, []byte{0, 0, 0, 1, 0x67}) || !bytes.Contains(first, []byte{0x65}) {
		t.Fatal("the first picture lacks an SPS or a keyframe slice")
	}
	frame[100]++
	time.Sleep(20 * time.Millisecond)
	next, err := e.Encode(frame)
	if err != nil {
		t.Fatal(err)
	}
	if len(next) >= len(first) {
		t.Fatalf("a nearly identical frame took %d bytes, the keyframe %d", len(next), len(first))
	}
}
