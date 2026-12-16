//go:build linux

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// startLabwc runs a private headless labwc (a real wlroots compositor with no screen attached) and returns the
// runtime directory and socket name. The test is skipped where labwc is not installed.
func startLabwc(t *testing.T) (runtime, socket string) {
	t.Helper()
	path, err := exec.LookPath("labwc")
	if err != nil {
		t.Skip("labwc is not installed")
	}
	runtime = t.TempDir()
	os.Chmod(runtime, 0o700)
	conf := filepath.Join(runtime, "conf")
	os.MkdirAll(conf, 0o755)
	cmd := exec.Command(path, "-C", conf)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + runtime, "XDG_RUNTIME_DIR=" + runtime,
		"WLR_BACKENDS=headless", "WLR_LIBINPUT_NO_DEVICES=1", "WLR_RENDERER=pixman"}
	var logbuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logbuf, &logbuf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			select {
			case <-time.After(10 * time.Millisecond):
			}
		}
		cmd.Process.Signal(syscall.Signal(0))
		werr := cmd.Process.Kill()
		st, _ := cmd.Process.Wait()
		t.Logf("labwc kill=%v state=%v", werr, st)
		if t.Failed() {
			t.Logf("labwc said:\n%s", logbuf.String())
		}
	})
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(filepath.Join(runtime, "wayland-0")); err == nil {
			time.Sleep(300 * time.Millisecond)
			return runtime, "wayland-0"
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("labwc did not start")
	return
}

func openWlr(t *testing.T) (*wlrScreen, string, string) {
	rt, sock := startLabwc(t)
	t.Setenv("XDG_RUNTIME_DIR", rt)
	s, err := newWlroots(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, rt, sock
}

func TestWlrCapturesTheScreen(t *testing.T) {
	s, _, _ := openWlr(t)
	f, err := s.Frame()
	if err != nil {
		t.Fatal(err)
	}
	if f.W < 100 || f.H < 100 || len(f.Pix) != f.W*f.H*4 {
		t.Fatalf("frame %dx%d, %d bytes", f.W, f.H, len(f.Pix))
	}
	for i := 3; i < len(f.Pix); i += 4 {
		if f.Pix[i] != 255 {
			t.Fatal("alpha is not opaque")
		}
	}
}

func diffIn(a, b Frame, x0, y0, x1, y1 int) int {
	n := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			i := (y*a.W + x) * 4
			if !bytes.Equal(a.Pix[i:i+3], b.Pix[i:i+3]) {
				n++
			}
		}
	}
	return n
}

func TestWlrPointerPositionAndButtons(t *testing.T) {
	s, _, _ := openWlr(t)
	before, _ := s.Frame()
	s.Pointer(100, 100, 4) // right button: the compositor's root menu opens at the pointer
	s.Pointer(100, 100, 0)
	time.Sleep(500 * time.Millisecond)
	after, _ := s.Frame()
	if n := diffIn(before, after, 100, 100, 260, 220); n < 500 {
		t.Fatalf("a right click at 100,100 changed only %d pixels there; no menu opened", n)
	}
	if n := diffIn(before, after, 700, 400, 900, 600); n != 0 {
		t.Fatalf("%d pixels changed far from the click", n)
	}
}

// typedFile runs a real terminal in the compositor with `cat` writing what it receives to a file.
func typedFile(t *testing.T, s *wlrScreen, rt, sock string) string {
	term, err := exec.LookPath("lxterminal")
	if err != nil {
		t.Skip("lxterminal is not installed")
	}
	out := filepath.Join(rt, "typed.txt")
	script := filepath.Join(rt, "run.sh")
	os.WriteFile(script, []byte("#!/bin/sh\necho up > "+out+"\nexec cat >> "+out+"\n"), 0o755)
	cmd := exec.Command(term, "-e", script)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + rt, "XDG_RUNTIME_DIR=" + rt, "WAYLAND_DISPLAY=" + sock, "GDK_BACKEND=wayland", "LANG=C.UTF-8", "NO_AT_BRIDGE=1"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	base, _ := s.Frame()
	for i := 0; i < 60; i++ { // wait for the window to appear on screen
		time.Sleep(250 * time.Millisecond)
		f, _ := s.Frame()
		if diffIn(base, f, 0, 0, f.W, f.H) > 20000 {
			time.Sleep(700 * time.Millisecond)
			return out
		}
	}
	t.Skip("the terminal window never appeared")
	return ""
}

func tap(s *wlrScreen, sym uint32) {
	s.Key(sym, true)
	s.Key(sym, false)
}

func TestWlrTyping(t *testing.T) {
	s, rt, sock := openWlr(t)
	out := typedFile(t, s, rt, sock)
	s.Pointer(600, 400, 1) // click inside the terminal window
	s.Pointer(600, 400, 0)
	time.Sleep(600 * time.Millisecond)         // let the compositor give the window focus
	for _, c := range "hello, MeshPilot 42!" { // capitals are sent the way a browser sends them: Shift held
		if c >= 'A' && c <= 'Z' {
			s.Key(0xffe1, true)
			tap(s, uint32(c))
			s.Key(0xffe1, false)
		} else {
			tap(s, uint32(c))
		}
	}
	tap(s, 0x1000416) // Ж: not in the starting keymap, so this makes a new keymap and keyboard
	tap(s, 0xe9)      // é
	want := "up\nhello, MeshPilot 42!Жé\n"
	tap(s, 0xff0d) // Return
	s.Key(0xffe3, true)
	tap(s, 'd') // Ctrl+D ends cat
	s.Key(0xffe3, false)
	var got []byte
	for i := 0; i < 40; i++ {
		time.Sleep(150 * time.Millisecond)
		if got, _ = os.ReadFile(out); string(got) == want {
			break
		}
	}
	if string(got) != want {
		t.Fatalf("the terminal received %q, want %q", got, want)
	}
}

func TestWlrFailsCleanlyWithoutACompositor(t *testing.T) {
	if _, err := newWlroots("no-such-socket-here"); err == nil {
		t.Fatal("expected an error")
	}
}
