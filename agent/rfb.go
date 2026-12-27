package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"net"
	"sync"
	"time"
)

const (
	encRaw         = 0
	encDesktopSize = -223
	encCursor      = -239
	maxCutText     = 1 << 20
	tick           = 40 * time.Millisecond
	pacedTick      = 15 * time.Millisecond // how often a paced screen is checked for a change
	staleFrame     = 100 * time.Millisecond
)

// pacedScreen is a screen backend that never changes a frame it has returned, and can be captured while the last
// picture is still being encoded. Its client gets a picture as soon as it asks for one, not on the next tick, and
// the next capture overlaps the current encode.
type pacedScreen interface{ Paced() }

// grabbed is a frame captured ahead of the request that will use it.
type grabbed struct {
	f   Frame
	err error
	at  time.Time
}

type updateRequest struct {
	incremental bool
	x, y, w, h  int
}

// session serves one RFB client.
type session struct {
	conn net.Conn
	r    *bufio.Reader
	cap  Capturer
	inj  Injector
	name string

	wmu sync.Mutex // serialises writes to the client

	mu          sync.Mutex
	pf          pixelFormat
	pending     *updateRequest
	desktopSize bool
	sentW       int
	sentH       int
	lastHash    uint64
	haveHash    bool
	forceFull   bool
	wantCursor  bool // the client can draw a pointer from a shape we send
	sendCursor  bool // the shape has not been sent since the client's format last changed
	sentShape   *cursorShape

	wake  chan struct{} // a request has arrived
	ahead chan grabbed  // used by the updater alone

	wantH264 bool         // the client can decode H.264 and this machine can encode it
	tiles    []*videoTile // the running encoders, made on first use and again after a resize
	encW     int
	encH     int
	noStrips bool // encoding in strips failed, so the screen is encoded whole

	done      <-chan struct{}
	casting   bool // live video is being pushed; screenshot updates are paused
	castTried bool
}

func newSession(conn net.Conn, r *bufio.Reader, c Capturer, i Injector, name string) *session {
	return &session{conn: conn, r: r, cap: c, inj: i, name: name, pf: defaultFormat, wake: make(chan struct{}, 1)}
}

func (s *session) write(b []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.conn.Write(b)
	return err
}

func (s *session) handshake() error {
	if err := s.write([]byte("RFB 003.008\n")); err != nil {
		return err
	}
	ver := make([]byte, 12)
	if _, err := io.ReadFull(s.r, ver); err != nil {
		return err
	}
	if string(ver) != "RFB 003.008\n" && string(ver) != "RFB 003.007\n" {
		return fmt.Errorf("unsupported protocol version %q", ver)
	}
	// One security type: None. Access was already authenticated by the preamble.
	if err := s.write([]byte{1, 1}); err != nil {
		return err
	}
	choice := make([]byte, 1)
	if _, err := io.ReadFull(s.r, choice); err != nil {
		return err
	}
	if choice[0] != 1 {
		return errors.New("client chose an unsupported security type")
	}
	if string(ver) == "RFB 003.008\n" {
		if err := s.write([]byte{0, 0, 0, 0}); err != nil {
			return err
		}
	}
	if _, err := io.ReadFull(s.r, make([]byte, 1)); err != nil { // ClientInit (shared flag)
		return err
	}
	f, err := s.cap.Frame()
	if err != nil {
		return err
	}
	s.sentW, s.sentH = f.W, f.H
	var b bytes.Buffer
	binary.Write(&b, binary.BigEndian, uint16(f.W))
	binary.Write(&b, binary.BigEndian, uint16(f.H))
	b.Write(s.pf.marshal())
	binary.Write(&b, binary.BigEndian, uint32(len(s.name)))
	b.WriteString(s.name)
	return s.write(b.Bytes())
}

func (s *session) serve() error {
	if err := s.handshake(); err != nil {
		return err
	}
	done := make(chan struct{})
	s.done = done
	defer close(done)
	defer s.stopEncoder()
	go s.updater(done)
	for {
		if err := s.readMessage(); err != nil {
			return err
		}
	}
}

func (s *session) readMessage() error {
	t, err := s.r.ReadByte()
	if err != nil {
		return err
	}
	switch t {
	case 0: // SetPixelFormat
		b := make([]byte, 19)
		if _, err := io.ReadFull(s.r, b); err != nil {
			return err
		}
		pf, err := parsePixelFormat(b[3:])
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.pf, s.forceFull, s.sendCursor = pf, true, true
		s.mu.Unlock()
	case 2: // SetEncodings
		b := make([]byte, 3)
		if _, err := io.ReadFull(s.r, b); err != nil {
			return err
		}
		n := int(binary.BigEndian.Uint16(b[1:]))
		enc := make([]byte, 4*n)
		if _, err := io.ReadFull(s.r, enc); err != nil {
			return err
		}
		ds, cur, vid := false, false, false
		var asked bool
		for i := 0; i < n; i++ {
			switch int32(binary.BigEndian.Uint32(enc[4*i:])) {
			case encDesktopSize:
				ds = true
			case encCursor:
				cur = true
			case encH264:
				vid, asked = true, true
			}
		}
		_, ours := s.cap.(localCursor)
		vid = vid && h264Usable()
		s.mu.Lock()
		s.wantH264 = vid
		s.desktopSize = ds
		s.wantCursor, s.sendCursor = cur && ours, cur && ours
		s.mu.Unlock()
		s.maybeStartCast(asked)
	case 3: // FramebufferUpdateRequest
		b := make([]byte, 9)
		if _, err := io.ReadFull(s.r, b); err != nil {
			return err
		}
		req := &updateRequest{incremental: b[0] != 0,
			x: int(binary.BigEndian.Uint16(b[1:])), y: int(binary.BigEndian.Uint16(b[3:])),
			w: int(binary.BigEndian.Uint16(b[5:])), h: int(binary.BigEndian.Uint16(b[7:]))}
		s.mu.Lock()
		s.pending = req
		s.mu.Unlock()
		select {
		case s.wake <- struct{}{}:
		default:
		}
	case 4: // KeyEvent
		b := make([]byte, 7)
		if _, err := io.ReadFull(s.r, b); err != nil {
			return err
		}
		s.inj.Key(binary.BigEndian.Uint32(b[3:]), b[0] != 0)
	case 5: // PointerEvent
		b := make([]byte, 5)
		if _, err := io.ReadFull(s.r, b); err != nil {
			return err
		}
		s.inj.Pointer(int(binary.BigEndian.Uint16(b[1:])), int(binary.BigEndian.Uint16(b[3:])), b[0])
	case 6: // ClientCutText
		b := make([]byte, 7)
		if _, err := io.ReadFull(s.r, b); err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(b[3:])
		if n > maxCutText {
			return errors.New("clipboard text too large")
		}
		txt := make([]byte, n)
		if _, err := io.ReadFull(s.r, txt); err != nil {
			return err
		}
		s.inj.Clipboard(string(txt)) // RFB cut text is Latin-1; callers treat it as opaque bytes
	default:
		return fmt.Errorf("unknown client message %d", t)
	}
	return nil
}

func (s *session) updater(done <-chan struct{}) {
	every, wake := tick, chan struct{}(nil) // a nil channel never fires
	if _, ok := s.cap.(pacedScreen); ok {
		every, wake = pacedTick, s.wake
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
		case <-wake:
		}
		if err := s.maybeSend(); err != nil {
			s.conn.Close()
			return
		}
	}
}

// frame returns the screen as it is now, or as it was captured while the last picture was being encoded.
func (s *session) frame() (Frame, error) {
	if s.ahead != nil {
		g := <-s.ahead
		s.ahead = nil
		if g.err == nil && time.Since(g.at) < staleFrame {
			return g.f, nil
		}
	}
	return s.cap.Frame()
}

// captureAhead starts the next capture, so it runs while this picture is encoded and sent.
func (s *session) captureAhead() {
	if _, ok := s.cap.(pacedScreen); !ok {
		return
	}
	ch := make(chan grabbed, 1)
	s.ahead = ch
	go func() {
		at := time.Now()
		f, err := s.cap.Frame()
		ch <- grabbed{f, err, at}
	}()
}

func (s *session) maybeSend() error {
	s.mu.Lock()
	req := s.pending
	pf, ds, force := s.pf, s.desktopSize, s.forceFull
	cursor := s.wantCursor && s.sendCursor
	wantCursor := s.wantCursor
	casting := s.casting
	s.mu.Unlock()
	if req == nil || casting {
		return nil
	}
	shape := s.cursorNow()
	if wantCursor && !shape.equal(s.sentShape) {
		cursor = true
	}
	f, err := s.frame()
	if err != nil || f.W < 1 || f.H < 1 || len(f.Pix) != f.W*f.H*4 {
		// transient capture failure: try again on the next tick
		return nil
	}
	hash := maphash.Bytes(hashSeed, f.Pix)
	resized := f.W != s.sentW || f.H != s.sentH
	s.mu.Lock()
	changed := !s.haveHash || hash != s.lastHash
	s.mu.Unlock()
	if resized && !ds {
		return nil // client cannot follow a size change; keep the old size rather than corrupt the image
	}
	all := !req.incremental || force
	picture := !req.incremental || changed || resized || force
	if !picture && !cursor {
		return nil
	}
	var body bytes.Buffer
	rects := uint16(0)
	rect := func(x, y, w, h int, enc int32) {
		binary.Write(&body, binary.BigEndian, [4]uint16{uint16(x), uint16(y), uint16(w), uint16(h)})
		binary.Write(&body, binary.BigEndian, enc)
		rects++
	}
	if resized {
		rect(0, 0, f.W, f.H, encDesktopSize)
		s.sentW, s.sentH = f.W, f.H
	} else if picture {
		s.captureAhead()
		if video, ok := s.encodeVideo(f, all); ok {
			for _, v := range video {
				rect(v.x, 0, v.w, f.H, encH264)
				flags := uint32(0)
				if v.fresh {
					flags = 1 // start a new decoder: the stream begins with a keyframe
				}
				binary.Write(&body, binary.BigEndian, uint32(len(v.p)))
				binary.Write(&body, binary.BigEndian, flags)
				body.Write(v.p)
			}
		} else {
			x, y, w, h := clip(req, f.W, f.H)
			if w == 0 || h == 0 {
				return nil
			}
			rect(x, y, w, h, encRaw)
			body.Write(encodeRect(f, x, y, w, h, pf))
		}
	}
	if cursor {
		body.Write(shape.rect(pf))
		rects++
	}
	if rects == 0 {
		return nil
	}
	// The request is answered once the update is built. Clearing it only after the write could erase the client's
	// next request, which a fast client sends as soon as it has this update.
	s.mu.Lock()
	s.pending = nil
	s.mu.Unlock()
	msg := binary.BigEndian.AppendUint16([]byte{0, 0}, rects)
	if err := s.write(append(msg, body.Bytes()...)); err != nil {
		return err
	}
	s.mu.Lock()
	if cursor {
		s.sendCursor, s.sentShape = false, shape
	}
	// A cursor sent on its own leaves the picture owing.
	if picture {
		s.lastHash, s.haveHash, s.forceFull = hash, true, false
	}
	s.mu.Unlock()
	return nil
}

func clip(r *updateRequest, w, h int) (x, y, cw, ch int) {
	x, y = r.x, r.y
	if x >= w || y >= h {
		return 0, 0, 0, 0
	}
	cw, ch = r.w, r.h
	if x+cw > w {
		cw = w - x
	}
	if y+ch > h {
		ch = h - y
	}
	return
}
