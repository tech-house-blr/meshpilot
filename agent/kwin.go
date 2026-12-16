//go:build linux

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// The KDE backend. KWin does not offer the wlroots screencopy protocol, and the desktop portal would ask for consent
// each time and need a PipeWire client. KWin does let a program that declares it in its desktop entry take a
// screenshot over D-Bus and send input through its fake-input protocol, with no prompt. The desktop entry, written
// by install-service, is what makes the desktop trust this one program for those two things and nothing else.

const kwinDesktopID = "meshpilot-agent.desktop"

// desktopEntry is the text of the desktop entry that lets KWin trust the program at exe.
func desktopEntry(exe string) string {
	return "[Desktop Entry]\nType=Application\nName=MeshPilot agent\nComment=Shows this screen to your MeshPilot server and accepts its input\n" +
		"Exec=" + exe + "\nNoDisplay=true\nTerminal=false\n" +
		"X-KDE-DBUS-Restricted-Interfaces=org.kde.KWin.ScreenShot2\nX-KDE-Wayland-Interfaces=org_kde_kwin_fake_input,zkde_screencast_unstable_v1\n"
}

func applicationsDir() (string, error) {
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "applications"), nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".local", "share", "applications"), nil
}

// ensureKwinEntry writes the desktop entry for the running program if it is missing or points elsewhere, and says
// whether it changed anything (KWin needs a moment to notice).
func ensureKwinEntry(exe string) (bool, error) {
	dir, err := applicationsDir()
	if err != nil {
		return false, err
	}
	path := filepath.Join(dir, kwinDesktopID)
	want := desktopEntry(exe)
	if b, err := os.ReadFile(path); err == nil && string(b) == want {
		return false, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
		return false, err
	}
	for _, t := range []string{"kbuildsycoca6", "kbuildsycoca5"} {
		if p, err := exec.LookPath(t); err == nil {
			exec.Command(p).Run()
			break
		}
	}
	return true, nil
}

func removeKwinEntry() {
	if dir, err := applicationsDir(); err == nil {
		os.Remove(filepath.Join(dir, kwinDesktopID))
	}
}

// haveKwin is true on a machine that has KWin installed, even when the installer runs outside the desktop session.
func haveKwin() bool {
	_, err := exec.LookPath("kwin_wayland")
	return err == nil
}

// onKDE reports whether the Wayland session is KWin's.
func onKDE() bool {
	for _, v := range []string{"XDG_CURRENT_DESKTOP", "XDG_SESSION_DESKTOP", "DESKTOP_SESSION"} {
		if strings.Contains(strings.ToUpper(os.Getenv(v)), "KDE") {
			return true
		}
	}
	return false
}

type kwinScreen struct {
	bus     *dbus.Conn
	display string
	w       *wlConn
	fake    uint32
	clip    clipboardSetter
	start   time.Time

	mu      sync.Mutex
	buttons uint8
	shift   bool // the browser's own shift key is down
	held    map[uint32]kwinHeld
	lastW   int
	lastH   int
}

type kwinHeld struct {
	code    uint32
	shifted bool // we pressed shift for it
}

func newKwin(display string) (*kwinScreen, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	changed, err := ensureKwinEntry(exe)
	if err != nil {
		return nil, fmt.Errorf("could not write the desktop entry KDE needs to trust this program: %w", err)
	}
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("no session bus: %w", err)
	}
	s := &kwinScreen{bus: bus, start: time.Now(), held: map[uint32]kwinHeld{}}
	disp := display
	if disp == "" {
		disp = os.Getenv("WAYLAND_DISPLAY")
	}
	s.display = disp
	s.clip = newClipboard("wayland", disp)

	// KWin reads new desktop entries a moment after they appear, so the first run after install retries.
	wait := 2 * time.Second
	if changed {
		wait = 15 * time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		if s.w, s.fake, err = openFakeInput(display); err == nil {
			if _, err = s.Frame(); err == nil {
				break
			}
		}
		if s.w != nil {
			s.w.Close()
			s.w = nil
		}
		if time.Now().After(deadline) {
			bus.Close()
			if strings.Contains(err.Error(), "not authorized") {
				return nil, fmt.Errorf("KDE has not accepted this program yet (%v). Log out and in again, or run: kbuildsycoca6", err)
			}
			return nil, err
		}
		time.Sleep(time.Second)
	}
	return s, nil
}

// openFakeInput connects to the compositor and binds KWin's fake-input global, which it only shows to programs
// its desktop entry names.
func openFakeInput(display string) (*wlConn, uint32, error) {
	w, err := dialWayland(display)
	if err != nil {
		return nil, 0, err
	}
	type global struct{ name, ver uint32 }
	var fake global
	reg := w.newID(func(op uint16, a []byte) {
		if op != 0 {
			return
		}
		iface, n, ok := wlString(a[4:])
		if ok && iface == "org_kde_kwin_fake_input" && len(a) >= 4+n+4 {
			fake = global{le32(a), le32(a[4+n:])}
		}
	})
	w.send(1, 1, wb().u32(reg).b, -1)
	if err := w.roundtrip(); err != nil {
		w.Close()
		return nil, 0, err
	}
	if fake.name == 0 {
		w.Close()
		return nil, 0, errors.New("KDE did not offer its fake-input protocol to this program (not authorized)")
	}
	ver := fake.ver
	if ver > 6 {
		ver = 6
	}
	id := w.newID(nil)
	w.send(reg, 0, wb().u32(fake.name).str("org_kde_kwin_fake_input").u32(ver).u32(id).b, -1)
	w.send(id, 0, wb().str("MeshPilot agent").str("remote control from your MeshPilot server").b, -1) // authenticate
	if err := w.roundtrip(); err != nil {
		w.Close()
		return nil, 0, err
	}
	return w, id, nil
}

func (s *kwinScreen) Close() {
	if s.w != nil {
		s.w.Close()
	}
	s.bus.Close()
}

// Frame takes one screenshot of the whole workspace in logical pixels, so positions the browser sends match it.
func (s *kwinScreen) Frame() (Frame, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return Frame{}, err
	}
	type result struct {
		b   []byte
		err error
	}
	done := make(chan result, 1)
	go func() { b, err := io.ReadAll(r); r.Close(); done <- result{b, err} }()
	var meta map[string]dbus.Variant
	call := s.bus.Object("org.kde.KWin", "/org/kde/KWin/ScreenShot2").Call("org.kde.KWin.ScreenShot2.CaptureWorkspace", 0,
		map[string]dbus.Variant{"include-cursor": dbus.MakeVariant(false), "native-resolution": dbus.MakeVariant(false)}, dbus.UnixFD(w.Fd()))
	w.Close()
	if call.Err != nil {
		<-done
		return Frame{}, call.Err
	}
	if err := call.Store(&meta); err != nil {
		<-done
		return Frame{}, err
	}
	res := <-done
	if res.err != nil {
		return Frame{}, res.err
	}
	num := func(k string) int {
		if v, ok := meta[k]; ok {
			if n, ok := v.Value().(uint32); ok {
				return int(n)
			}
		}
		return 0
	}
	width, height, stride, format := num("width"), num("height"), num("stride"), num("format")
	if width < 1 || height < 1 || stride < width*4 || len(res.b) < stride*height {
		return Frame{}, fmt.Errorf("unexpected screenshot (%dx%d, stride %d, %d bytes)", width, height, stride, len(res.b))
	}
	pix, err := qimageToRGBA(res.b, width, height, stride, format)
	if err != nil {
		return Frame{}, err
	}
	s.mu.Lock()
	s.lastW, s.lastH = width, height
	s.mu.Unlock()
	return Frame{W: width, H: height, Pix: pix}, nil
}

// QImage formats KWin sends: 4 RGB32, 5 ARGB32, 6 ARGB32 premultiplied (stored as B,G,R,A bytes on little-endian),
// and 16, 17, 18 for RGBX8888, RGBA8888, RGBA8888 premultiplied.
func qimageToRGBA(b []byte, w, h, stride, format int) ([]byte, error) {
	bgr := false
	switch format {
	case 4, 5, 6:
		bgr = true
	case 16, 17, 18:
	default:
		return nil, fmt.Errorf("unsupported screenshot format %d", format)
	}
	out := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		src := b[y*stride : y*stride+w*4]
		dst := out[y*w*4 : (y+1)*w*4]
		for x := 0; x < w*4; x += 4 {
			if bgr {
				dst[x], dst[x+1], dst[x+2] = src[x+2], src[x+1], src[x]
			} else {
				dst[x], dst[x+1], dst[x+2] = src[x], src[x+1], src[x+2]
			}
			dst[x+3] = 0xff
		}
	}
	return out, nil
}

func (s *kwinScreen) now() uint32 { return uint32(time.Since(s.start).Milliseconds()) }

// fake_input requests.
const (
	fiButton         = 2
	fiAxis           = 3
	fiMotionAbsolute = 9
	fiKeyboardKey    = 10
)

func (s *kwinScreen) Pointer(x, y int, buttons uint8) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fake == 0 || s.lastW < 1 {
		return
	}
	x, y = clamp(x, 0, s.lastW-1), clamp(y, 0, s.lastH-1)
	s.w.send(s.fake, fiMotionAbsolute, wb().fixed(float64(x)).fixed(float64(y)).b, -1)
	for bit := 0; bit < 3; bit++ {
		was, is := s.buttons&(1<<bit) != 0, buttons&(1<<bit) != 0
		if was != is {
			st := uint32(0)
			if is {
				st = 1
			}
			s.w.send(s.fake, fiButton, wb().u32(rfbToEvdev[bit]).u32(st).b, -1)
		}
	}
	for bit, d := range [4]struct {
		axis uint32
		dir  float64
	}{{0, -1}, {0, 1}, {1, -1}, {1, 1}} {
		if buttons&(1<<(bit+3)) != 0 && s.buttons&(1<<(bit+3)) == 0 {
			s.w.send(s.fake, fiAxis, wb().u32(d.axis).fixed(d.dir*15).b, -1)
		}
	}
	s.buttons = buttons & 0x7f
}

const evShift = 42 // KEY_LEFTSHIFT

// Key sends a key by its position on a US keyboard, which is all KDE's fake-input protocol takes. Letters, digits,
// punctuation and the usual control keys work; other layouts and characters outside ASCII do not.
func (s *kwinScreen) Key(sym uint32, down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fake == 0 {
		return
	}
	if !down {
		if h, ok := s.held[sym]; ok {
			s.w.send(s.fake, fiKeyboardKey, wb().u32(h.code).u32(0).b, -1)
			if h.shifted {
				s.w.send(s.fake, fiKeyboardKey, wb().u32(evShift).u32(0).b, -1)
			}
			delete(s.held, sym)
			return
		}
	}
	code, needShift, ok := usKey(sym)
	if !ok {
		return
	}
	if sym == 0xffe1 || sym == 0xffe2 {
		s.shift = down
	}
	if !down {
		s.w.send(s.fake, fiKeyboardKey, wb().u32(code).u32(0).b, -1)
		return
	}
	if _, again := s.held[sym]; again {
		return
	}
	h := kwinHeld{code: code}
	if needShift && !s.shift {
		s.w.send(s.fake, fiKeyboardKey, wb().u32(evShift).u32(1).b, -1)
		h.shifted = true
	}
	s.w.send(s.fake, fiKeyboardKey, wb().u32(code).u32(1).b, -1)
	s.held[sym] = h
}

// LocalCursor says the screenshots carry no pointer; the browser draws it (see cursor.go).
func (s *kwinScreen) LocalCursor() bool { return true }

func (s *kwinScreen) Clipboard(text string) { s.clip.Set(text) }

var usUnshifted = map[rune]uint32{}
var usShifted = map[rune]uint32{}

func init() {
	for i, c := range "1234567890-=" {
		usUnshifted[c] = uint32(2 + i)
	}
	for i, c := range "!@#$%^&*()_+" {
		usShifted[c] = uint32(2 + i)
	}
	for i, c := range "qwertyuiop[]" {
		usUnshifted[c] = uint32(16 + i)
	}
	for i, c := range "QWERTYUIOP{}" {
		usShifted[c] = uint32(16 + i)
	}
	for i, c := range "asdfghjkl;'`" {
		usUnshifted[c] = uint32(30 + i)
	}
	for i, c := range "ASDFGHJKL:\"~" {
		usShifted[c] = uint32(30 + i)
	}
	usUnshifted['\\'], usShifted['|'] = 43, 43
	for i, c := range "zxcvbnm,./" {
		usUnshifted[c] = uint32(44 + i)
	}
	for i, c := range "ZXCVBNM<>?" {
		usShifted[c] = uint32(44 + i)
	}
	usUnshifted[' '] = 57
}

var specialKeys = map[uint32]uint32{
	0xff08: 14, 0xff09: 15, 0xff0d: 28, 0xff1b: 1, 0xffff: 111, 0xff63: 110,
	0xff50: 102, 0xff51: 105, 0xff52: 103, 0xff53: 106, 0xff54: 108, 0xff55: 104, 0xff56: 109, 0xff57: 107,
	0xffe1: 42, 0xffe2: 54, 0xffe3: 29, 0xffe4: 97, 0xffe9: 56, 0xffea: 100, 0xffeb: 125, 0xffec: 126,
	0xffe5: 58, 0xff67: 127, 0xff8d: 96,
}

// usKey maps an X11 keysym to a Linux key code on a US keyboard, and whether shift is needed to get it.
func usKey(sym uint32) (code uint32, shift, ok bool) {
	if c, ok := specialKeys[sym]; ok {
		return c, false, true
	}
	if sym >= 0xffbe && sym <= 0xffc7 { // F1-F10
		return 59 + (sym - 0xffbe), false, true
	}
	if sym == 0xffc8 {
		return 87, false, true
	}
	if sym == 0xffc9 {
		return 88, false, true
	}
	if sym >= 0x20 && sym < 0x7f {
		if c, ok := usUnshifted[rune(sym)]; ok {
			return c, false, true
		}
		if c, ok := usShifted[rune(sym)]; ok {
			return c, true, true
		}
	}
	if sym >= 0xffb0 && sym <= 0xffb9 { // keypad digits act as the digit row
		return usUnshifted[rune('0'+sym-0xffb0)], false, true
	}
	return 0, false, false
}
