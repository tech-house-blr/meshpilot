//go:build linux

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// A small Wayland client written against the wire protocol, so the agent needs no C libraries.
// Messages are: object id (4 bytes), size<<16 | opcode (4 bytes), then the arguments.

type wlHandler func(op uint16, args []byte)

type wlConn struct {
	c        *net.UnixConn
	wmu      sync.Mutex
	mu       sync.Mutex
	next     uint32
	handlers map[uint32]wlHandler
	err      error
	closed   chan struct{}
}

func dialWayland(display string) (*wlConn, error) {
	if display == "" {
		display = os.Getenv("WAYLAND_DISPLAY")
	}
	if display == "" {
		return nil, errors.New("WAYLAND_DISPLAY is not set")
	}
	path := display
	if !filepath.IsAbs(path) {
		dir := os.Getenv("XDG_RUNTIME_DIR")
		if dir == "" {
			return nil, errors.New("XDG_RUNTIME_DIR is not set")
		}
		path = filepath.Join(dir, display)
	}
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("cannot connect to Wayland display %q: %w", display, err)
	}
	w := &wlConn{c: c, next: 1, handlers: map[uint32]wlHandler{}, closed: make(chan struct{})}
	w.handlers[1] = w.displayEvent
	go w.read()
	return w, nil
}

func (w *wlConn) Close() { w.c.Close() }

func (w *wlConn) fail(err error) {
	w.mu.Lock()
	if w.err == nil {
		w.err = err
		close(w.closed)
	}
	w.mu.Unlock()
	w.c.Close()
}

func (w *wlConn) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

func (w *wlConn) displayEvent(op uint16, a []byte) {
	switch op {
	case 0: // error(object, code, message)
		msg, _, _ := wlString(a[8:])
		w.fail(fmt.Errorf("the compositor reported an error (object %d, code %d): %s", le32(a), le32(a[4:]), msg))
	case 1: // delete_id
		w.mu.Lock()
		delete(w.handlers, le32(a))
		w.mu.Unlock()
	}
}

// newID allocates an object id and registers its event handler (which runs on the reading goroutine).
func (w *wlConn) newID(h wlHandler) uint32 {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.next++
	if h != nil {
		w.handlers[w.next] = h
	}
	return w.next
}

func (w *wlConn) read() {
	var buf []byte
	tmp := make([]byte, 65536)
	oob := make([]byte, 256)
	for {
		n, oobn, _, _, err := w.c.ReadMsgUnix(tmp, oob)
		if oobn > 0 { // we never expect descriptors from the compositor; close any so they do not leak
			if msgs, e := syscall.ParseSocketControlMessage(oob[:oobn]); e == nil {
				for _, m := range msgs {
					if fds, e := syscall.ParseUnixRights(&m); e == nil {
						for _, fd := range fds {
							syscall.Close(fd)
						}
					}
				}
			}
		}
		if err != nil {
			w.fail(err)
			return
		}
		buf = append(buf, tmp[:n]...)
		for len(buf) >= 8 {
			size := int(le32(buf[4:]) >> 16)
			if size < 8 || size > 1<<20 {
				w.fail(errors.New("malformed message from the compositor"))
				return
			}
			if len(buf) < size {
				break
			}
			id, op := le32(buf), uint16(le32(buf[4:]))
			args := append([]byte(nil), buf[8:size]...)
			buf = buf[size:]
			w.mu.Lock()
			h := w.handlers[id]
			w.mu.Unlock()
			if h != nil {
				h(op, args)
			}
		}
	}
}

// send writes one request. fd >= 0 attaches a file descriptor to it.
func (w *wlConn) send(obj uint32, op uint16, args []byte, fd int) {
	msg := make([]byte, 8+len(args))
	binary.LittleEndian.PutUint32(msg, obj)
	binary.LittleEndian.PutUint32(msg[4:], uint32(len(msg))<<16|uint32(op))
	copy(msg[8:], args)
	var oob []byte
	if fd >= 0 {
		oob = syscall.UnixRights(fd)
	}
	w.wmu.Lock()
	_, _, err := w.c.WriteMsgUnix(msg, oob, nil)
	w.wmu.Unlock()
	if err != nil {
		w.fail(err)
	}
}

// roundtrip returns once the compositor has processed everything sent so far.
func (w *wlConn) roundtrip() error {
	done := make(chan struct{})
	id := w.newID(func(op uint16, a []byte) { close(done) })
	w.send(1, 0, wb().u32(id).b, -1)
	select {
	case <-done:
		return nil
	case <-w.closed:
		return w.Err()
	}
}

type wbuf struct{ b []byte }

func wb() *wbuf { return &wbuf{} }
func (w *wbuf) u32(v uint32) *wbuf {
	w.b = binary.LittleEndian.AppendUint32(w.b, v)
	return w
}
func (w *wbuf) i32(v int32) *wbuf     { return w.u32(uint32(v)) }
func (w *wbuf) fixed(v float64) *wbuf { return w.i32(int32(v * 256)) }
func (w *wbuf) str(s string) *wbuf {
	w.u32(uint32(len(s) + 1))
	w.b = append(w.b, s...)
	w.b = append(w.b, 0)
	for len(w.b)%4 != 0 {
		w.b = append(w.b, 0)
	}
	return w
}

func le32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }

// wlString reads a length-prefixed string and returns it with the number of bytes consumed.
func wlString(b []byte) (string, int, bool) {
	if len(b) < 4 {
		return "", 0, false
	}
	n := int(le32(b))
	pad := (n + 3) &^ 3
	if n == 0 || 4+pad > len(b) {
		return "", 4, n == 0
	}
	return string(b[4 : 4+n-1]), 4 + pad, true
}

// sharedFile makes an unlinked temporary file of the given size in the runtime directory, for wl_shm and keymaps.
func sharedFile(size int) (*os.File, error) {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	f, err := os.CreateTemp(dir, "meshpilot-shm-")
	if err != nil {
		return nil, err
	}
	os.Remove(f.Name())
	if err := f.Truncate(int64(size)); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
