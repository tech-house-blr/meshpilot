//go:build linux

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// KWin's screen-cast protocol (zkde_screencast_unstable_v1) makes a PipeWire node that carries the screen. Like
// fake input, KWin only offers it to a program whose desktop entry names it, and it shows no consent dialog.
// A GStreamer helper reads the node and encodes it.

const (
	scStreamRegion = 4 // request on zkde_screencast_unstable_v1
	scStreamClose  = 0 // request on the stream
	scPointerEmbed = 2 // KDE paints the real pointer into the video, so its shape is always right
)

type kwinCast struct {
	w   *wlConn
	cmd *exec.Cmd
	in  io.WriteCloser
	pk  chan []byte

	mu     sync.Mutex
	err    error
	closed bool
	stream uint32
}

// StartCast streams the whole workspace, w by h in logical pixels, as H.264.
func (s *kwinScreen) StartCast(w, h int) (castStream, error) {
	c := &kwinCast{pk: make(chan []byte, 64)}
	conn, err := dialWayland(s.display)
	if err != nil {
		return nil, err
	}
	c.w = conn
	type global struct{ name, ver uint32 }
	var sc global
	reg := conn.newID(func(op uint16, a []byte) {
		if op != 0 {
			return
		}
		iface, n, ok := wlString(a[4:])
		if ok && iface == "zkde_screencast_unstable_v1" && len(a) >= 4+n+4 {
			sc = global{le32(a), le32(a[4+n:])}
		}
	})
	conn.send(1, 1, wb().u32(reg).b, -1)
	if err := conn.roundtrip(); err != nil {
		conn.Close()
		return nil, err
	}
	if sc.name == 0 {
		conn.Close()
		return nil, errors.New("KDE did not offer its screen-cast protocol to this program (the desktop entry may need updating: run install-service)")
	}
	if sc.ver < 3 {
		conn.Close()
		return nil, errors.New("this KDE is too old for whole-screen casting")
	}
	ver := sc.ver
	if ver > 6 {
		ver = 6
	}
	id := conn.newID(nil)
	conn.send(reg, 0, wb().u32(sc.name).str("zkde_screencast_unstable_v1").u32(ver).u32(id).b, -1)
	node := make(chan uint32, 1)
	fail := make(chan error, 1)
	c.stream = conn.newID(func(op uint16, a []byte) {
		switch op {
		case 0: // closed
			c.fail(errors.New("KDE ended the screen cast"))
		case 1: // created(node)
			select {
			case node <- le32(a):
			default:
			}
		case 2: // failed(message)
			m, _, _ := wlString(a)
			select {
			case fail <- fmt.Errorf("KDE refused the screen cast: %s", m):
			default:
			}
		}
	})
	conn.send(id, scStreamRegion, wb().u32(c.stream).i32(0).i32(0).u32(uint32(w)).u32(uint32(h)).fixed(1).u32(scPointerEmbed).b, -1)
	var n uint32
	select {
	case n = <-node:
	case err := <-fail:
		c.Close()
		return nil, err
	case <-conn.closed:
		err := conn.Err()
		c.Close()
		return nil, err
	case <-time.After(5 * time.Second):
		c.Close()
		return nil, errors.New("KDE did not start the screen cast")
	}

	cmd := exec.Command("python3", "-c", castHelper, strconv.Itoa(int(n)))
	var errBuf limitedBuffer
	cmd.Stderr = &errBuf
	in, err := cmd.StdinPipe()
	if err != nil {
		c.Close()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		c.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		c.Close()
		return nil, err
	}
	c.cmd, c.in = cmd, in
	go func() {
		defer close(c.pk)
		hdr := make([]byte, 4)
		for {
			if _, err := io.ReadFull(out, hdr); err != nil {
				c.fail(fmt.Errorf("the video helper stopped: %s", errBuf.String()))
				return
			}
			n := binary.BigEndian.Uint32(hdr)
			if n == 0 || n > 32<<20 {
				c.fail(errors.New("the video helper sent a bad packet"))
				return
			}
			p := make([]byte, n)
			if _, err := io.ReadFull(out, p); err != nil {
				c.fail(fmt.Errorf("the video helper stopped: %s", errBuf.String()))
				return
			}
			c.pk <- p
		}
	}()
	return c, nil
}

func (c *kwinCast) Packets() <-chan []byte { return c.pk }

func (c *kwinCast) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *kwinCast) fail(err error) {
	c.mu.Lock()
	if c.err == nil && !c.closed {
		c.err = err
	}
	c.mu.Unlock()
}

func (c *kwinCast) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()
	if c.in != nil {
		c.in.Close()
	}
	if c.cmd != nil && c.cmd.Process != nil {
		c.cmd.Process.Kill()
		go c.cmd.Wait()
	}
	if c.w != nil {
		if c.stream != 0 {
			c.w.send(c.stream, scStreamClose, nil, -1)
		}
		c.w.Close()
	}
	// let the reader goroutine finish: it may be blocked sending into a full channel
	go func() {
		for range c.pk {
		}
	}()
}

// limitedBuffer keeps the last few hundred bytes the helper wrote to stderr, for the error message.
type limitedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Write(p)
	if l.b.Len() > 400 {
		s := l.b.Bytes()
		l.b = *bytes.NewBuffer(append([]byte(nil), s[len(s)-400:]...))
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.TrimSpace(l.b.String())
}
