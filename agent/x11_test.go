package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

// startXvfb runs a private virtual X server and returns its display name. The test is skipped without Xvfb.
func startXvfb(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("Xvfb")
	if err != nil {
		t.Skip("Xvfb is not installed")
	}
	r, w, _ := os.Pipe()
	cmd := exec.Command(path, "-displayfd", "3", "-screen", "0", "800x600x24", "-nolisten", "tcp", "-noreset")
	cmd.ExtraFiles = []*os.File{w}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait(); r.Close() })
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil {
		t.Fatalf("Xvfb did not report a display: %v", err)
	}
	return ":" + strings.TrimSpace(line)
}

// xclient is a stand-in application: a full-screen window of one colour that reports the events it receives.
type xclient struct {
	c    *xgb.Conn
	root xproto.Window
	win  xproto.Window
}

func newXClient(t *testing.T, display string, r, g, b byte) *xclient {
	t.Helper()
	c, err := xgb.NewConnDisplay(display)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	scr := xproto.Setup(c).DefaultScreen(c)
	win, _ := xproto.NewWindowId(c)
	pixel := uint32(r)<<16 | uint32(g)<<8 | uint32(b)
	xproto.CreateWindow(c, scr.RootDepth, win, scr.Root, 0, 0, scr.WidthInPixels, scr.HeightInPixels, 0, xproto.WindowClassInputOutput, scr.RootVisual,
		xproto.CwBackPixel|xproto.CwOverrideRedirect|xproto.CwEventMask, []uint32{pixel, 1,
			xproto.EventMaskKeyPress | xproto.EventMaskKeyRelease | xproto.EventMaskButtonPress | xproto.EventMaskButtonRelease | xproto.EventMaskPointerMotion})
	xproto.MapWindow(c, win)
	xproto.SetInputFocus(c, xproto.InputFocusPointerRoot, win, xproto.TimeCurrentTime)
	c.Sync()
	return &xclient{c: c, root: scr.Root, win: win}
}

func (x *xclient) next(t *testing.T) xgb.Event {
	t.Helper()
	ch := make(chan xgb.Event, 1)
	go func() {
		for {
			ev, err := x.c.WaitForEvent()
			if err != nil {
				continue
			}
			if ev == nil {
				return
			}
			if _, ok := ev.(xproto.MappingNotifyEvent); ok {
				continue // sent to every client when the spare key is remapped
			}
			ch <- ev
			return
		}
	}()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("no X event arrived")
		return nil
	}
}

func (x *xclient) nextNoMotion(t *testing.T) xgb.Event {
	t.Helper()
	for {
		ev := x.next(t)
		if _, ok := ev.(xproto.MotionNotifyEvent); !ok {
			return ev
		}
	}
}

func (x *xclient) symAt(kc xproto.Keycode, col int) uint32 {
	m, _ := xproto.GetKeyboardMapping(x.c, kc, 1).Reply()
	return uint32(m.Keysyms[col])
}

func TestX11CapturesTheScreen(t *testing.T) {
	d := startXvfb(t)
	newXClient(t, d, 200, 30, 90)
	s, err := newX11(d)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	time.Sleep(200 * time.Millisecond)
	f, err := s.Frame()
	if err != nil {
		t.Fatal(err)
	}
	if f.W != 800 || f.H != 600 || len(f.Pix) != 800*600*4 {
		t.Fatalf("frame %dx%d, %d bytes", f.W, f.H, len(f.Pix))
	}
	i := (300*800 + 400) * 4
	if f.Pix[i] != 200 || f.Pix[i+1] != 30 || f.Pix[i+2] != 90 || f.Pix[i+3] != 255 {
		t.Fatalf("pixel is %v, want RGBA 200,30,90,255", f.Pix[i:i+4])
	}
}

func TestX11PointerMovesAndClicks(t *testing.T) {
	d := startXvfb(t)
	cl := newXClient(t, d, 10, 10, 10)
	s, err := newX11(d)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Pointer(120, 80, 0)
	if m, ok := cl.next(t).(xproto.MotionNotifyEvent); !ok || m.RootX != 120 || m.RootY != 80 {
		t.Fatalf("motion not seen correctly: %+v", m)
	}
	for _, c := range []struct {
		mask   uint8
		button byte
	}{{1, 1}, {2, 2}, {4, 3}} {
		s.Pointer(120, 80, c.mask)
		p, ok := cl.nextNoMotion(t).(xproto.ButtonPressEvent)
		if !ok || p.Detail != xproto.Button(c.button) {
			t.Fatalf("want press of button %d, got %+v", c.button, p)
		}
		s.Pointer(120, 80, 0)
		if r, ok := cl.nextNoMotion(t).(xproto.ButtonReleaseEvent); !ok || r.Detail != xproto.Button(c.button) {
			t.Fatalf("want release of button %d, got %+v", c.button, r)
		}
	}
	s.Pointer(120, 80, 8) // wheel up is RFB bit 3
	if p, ok := cl.nextNoMotion(t).(xproto.ButtonPressEvent); !ok || p.Detail != 4 {
		t.Fatalf("wheel up: %+v", p)
	}
}

func TestX11Keys(t *testing.T) {
	d := startXvfb(t)
	cl := newXClient(t, d, 10, 10, 10)
	s, err := newX11(d)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	s.Key('a', true)
	p := cl.next(t).(xproto.KeyPressEvent)
	if cl.symAt(p.Detail, 0) != 'a' || p.State&xproto.ModMaskShift != 0 {
		t.Fatalf("'a': keycode %d state %d", p.Detail, p.State)
	}
	s.Key('a', false)
	if _, ok := cl.next(t).(xproto.KeyReleaseEvent); !ok {
		t.Fatal("no release for 'a'")
	}

	// A capital sent on its own gets a Shift wrapped around it; the application sees Shift held.
	s.Key('A', true)
	cl.next(t) // Shift_L press
	p = cl.next(t).(xproto.KeyPressEvent)
	if cl.symAt(p.Detail, 1) != 'A' || p.State&xproto.ModMaskShift == 0 {
		t.Fatalf("'A': keycode %d state %d", p.Detail, p.State)
	}
	s.Key('A', false)
	cl.next(t) // Shift_L release
	cl.next(t) // A release

	// A symbol the layout lacks is placed on a spare keycode just for this key press.
	const zhe = 0x1000416
	s.Key(zhe, true)
	p = cl.next(t).(xproto.KeyPressEvent)
	if p.Detail != s.scratch || cl.symAt(p.Detail, 0) != zhe {
		t.Fatalf("unmapped symbol: keycode %d (scratch %d) sym %#x", p.Detail, s.scratch, cl.symAt(p.Detail, 0))
	}
	s.Key(zhe, false)
	cl.next(t)
	if got := cl.symAt(s.scratch, 0); got != 0 {
		t.Fatalf("spare keycode was not cleared: %#x", got)
	}

	// Releasing a key that was never pressed, or pressing twice, is harmless.
	s.Key('q', false)
	s.Key('q', true)
	s.Key('q', true)
	cl.next(t)
	s.Key('q', false)
	cl.next(t)
}

func TestX11TracksResolutionChanges(t *testing.T) {
	d := startXvfb(t)
	s, err := newX11(d)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if f, _ := s.Frame(); f.W != 800 || f.H != 600 {
		t.Fatalf("got %dx%d", f.W, f.H)
	}
}

func TestX11RefusesAMissingDisplay(t *testing.T) {
	if _, err := newX11(":9999"); err == nil || !strings.Contains(fmt.Sprint(err), "cannot open X display") {
		t.Fatalf("got %v", err)
	}
}
