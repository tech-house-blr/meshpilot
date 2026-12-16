//go:build linux

package main

import (
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// wlrScreen captures with wlr-screencopy and injects input with the wlr virtual-pointer and virtual-keyboard
// protocols. Compositors built on wlroots (labwc, Sway, Hyprland, river, wayfire...) offer all three.
type wlrScreen struct {
	w *wlConn

	mu                                  sync.Mutex
	shm, seat, output, scMgr, vpMgr, vk uint32
	vpVer                               uint32
	outW, outH                          int
	lastW, lastH                        int

	// capture buffer, reused while the size stays the same
	file       interface{ Close() error }
	data       []byte
	pool, buf  uint32
	bw, bh, bs int
	bfmt       uint32

	ptr     uint32
	buttons uint8
	start   time.Time

	// keyboard
	kb      uint32
	syms    []uint32          // index i is evdev key i+1
	index   map[uint32]int    // keysym -> index
	held    map[uint32]uint32 // keysym -> evdev key currently down
	mods    uint32
	noInput string
	clip    clipboardSetter
}

const (
	wlShmArgb8888 = 0
	wlShmXrgb8888 = 1
	wlShmXbgr8888 = 0x34324258
	wlShmAbgr8888 = 0x34324241
)

func newWlroots(display string) (*wlrScreen, error) {
	w, err := dialWayland(display)
	if err != nil {
		return nil, err
	}
	s := &wlrScreen{w: w, start: time.Now(), index: map[uint32]int{}, held: map[uint32]uint32{}}
	disp := display
	if disp == "" {
		disp = "wayland-0"
	}
	s.clip = newClipboard("wayland", disp)

	type global struct {
		name, ver uint32
	}
	globals := map[string][]global{}
	reg := w.newID(func(op uint16, a []byte) {
		if op != 0 {
			return
		}
		iface, n, ok := wlString(a[4:])
		if !ok || len(a) < 4+n+4 {
			return
		}
		globals[iface] = append(globals[iface], global{le32(a), le32(a[4+n:])})
	})
	w.send(1, 1, wb().u32(reg).b, -1)
	if err := w.roundtrip(); err != nil {
		w.Close()
		return nil, err
	}
	bind := func(iface string, want uint32) (uint32, uint32) {
		gs := globals[iface]
		if len(gs) == 0 {
			return 0, 0
		}
		v := gs[0].ver
		if v > want {
			v = want
		}
		id := w.newID(nil)
		w.send(reg, 0, wb().u32(gs[0].name).str(iface).u32(v).u32(id).b, -1)
		return id, v
	}
	var v uint32
	if s.shm, _ = bind("wl_shm", 1); s.shm == 0 {
		w.Close()
		return nil, errors.New("the compositor has no wl_shm")
	}
	s.seat, _ = bind("wl_seat", 1)
	if gs := globals["wl_output"]; len(gs) > 0 {
		s.output = w.newID(func(op uint16, a []byte) {
			if op == 1 && len(a) >= 16 && le32(a)&1 != 0 { // mode: only the current one
				s.outW, s.outH = int(le32(a[4:])), int(le32(a[8:]))
			}
		})
		w.send(reg, 0, wb().u32(gs[0].name).str("wl_output").u32(1).u32(s.output).b, -1)
	}
	if s.scMgr, _ = bind("zwlr_screencopy_manager_v1", 1); s.scMgr == 0 || s.output == 0 {
		w.Close()
		return nil, fmt.Errorf("%w: this compositor does not support wlr-screencopy, and GNOME is not supported yet", errUnsupported)
	}
	s.vpMgr, s.vpVer = bind("zwlr_virtual_pointer_manager_v1", 2)
	s.vk, v = bind("zwp_virtual_keyboard_manager_v1", 1)
	_ = v
	if err := w.roundtrip(); err != nil {
		w.Close()
		return nil, err
	}
	if s.vpMgr == 0 || s.vk == 0 || s.seat == 0 {
		s.noInput = "the compositor lacks virtual pointer or keyboard support"
		log.Printf("warning: %s, so this screen is view-only", s.noInput)
	}
	if _, err := s.Frame(); err != nil {
		w.Close()
		return nil, err
	}
	s.lastW, s.lastH = s.bw, s.bh
	if s.noInput == "" {
		s.initPointer()
		s.initKeyboard(baseKeysyms())
	}
	return s, nil
}

func (s *wlrScreen) Close()      { s.w.Close() }
func (s *wlrScreen) now() uint32 { return uint32(time.Since(s.start).Milliseconds()) }

// ---------- capture ----------

func (s *wlrScreen) ensureBuffer(format uint32, w, h, stride int) error {
	if s.buf != 0 && s.bw == w && s.bh == h && s.bs == stride && s.bfmt == format {
		return nil
	}
	if s.buf != 0 {
		s.w.send(s.buf, 0, nil, -1)  // wl_buffer.destroy
		s.w.send(s.pool, 1, nil, -1) // wl_shm_pool.destroy
		syscall.Munmap(s.data)
		s.file.Close()
		s.buf, s.pool, s.data = 0, 0, nil
	}
	size := stride * h
	f, err := sharedFile(size)
	if err != nil {
		return err
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		f.Close()
		return err
	}
	s.pool = s.w.newID(nil)
	s.w.send(s.shm, 0, wb().u32(s.pool).i32(int32(size)).b, int(f.Fd()))
	s.buf = s.w.newID(nil)
	s.w.send(s.pool, 0, wb().u32(s.buf).i32(0).i32(int32(w)).i32(int32(h)).i32(int32(stride)).u32(format).b, -1)
	s.file, s.data, s.bw, s.bh, s.bs, s.bfmt = f, data, w, h, stride, format
	return nil
}

func (s *wlrScreen) Frame() (Frame, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.w.Err(); err != nil {
		return Frame{}, err
	}
	result := make(chan error, 1)
	var flags uint32
	var frame uint32
	frame = s.w.newID(func(op uint16, a []byte) {
		switch op {
		case 0: // buffer(format, width, height, stride)
			if len(a) < 16 {
				return
			}
			if err := s.ensureBuffer(le32(a), int(le32(a[4:])), int(le32(a[8:])), int(le32(a[12:]))); err != nil {
				result <- err
				return
			}
			s.w.send(frame, 0, wb().u32(s.buf).b, -1) // copy
		case 1: // flags
			if len(a) >= 4 {
				flags = le32(a)
			}
		case 2: // ready
			result <- nil
		case 3: // failed
			result <- errors.New("the compositor could not copy the screen")
		}
	})
	s.w.send(s.scMgr, 0, wb().u32(frame).i32(0).u32(s.output).b, -1) // capture_output, no cursor overlay
	var err error
	select {
	case err = <-result:
	case <-s.w.closed:
		err = s.w.Err()
	case <-time.After(3 * time.Second):
		err = errors.New("timed out waiting for the compositor")
	}
	s.w.send(frame, 1, nil, -1) // destroy
	if err != nil {
		return Frame{}, err
	}
	pix, err := s.convert(flags&1 != 0)
	if err != nil {
		return Frame{}, err
	}
	s.lastW, s.lastH = s.bw, s.bh
	return Frame{W: s.bw, H: s.bh, Pix: pix}, nil
}

// convert turns the shared buffer into R,G,B,A rows, undoing a vertical flip when the compositor asks.
func (s *wlrScreen) convert(yInvert bool) ([]byte, error) {
	var swap bool
	switch s.bfmt {
	case wlShmArgb8888, wlShmXrgb8888: // bytes in memory are B,G,R,A
		swap = true
	case wlShmXbgr8888, wlShmAbgr8888: // R,G,B,A
	default:
		return nil, fmt.Errorf("unsupported screen format %#x", s.bfmt)
	}
	out := make([]byte, s.bw*s.bh*4)
	for y := 0; y < s.bh; y++ {
		src := s.data[y*s.bs : y*s.bs+s.bw*4]
		dy := y
		if yInvert {
			dy = s.bh - 1 - y
		}
		dst := out[dy*s.bw*4 : (dy+1)*s.bw*4]
		for x := 0; x < len(src); x += 4 {
			if swap {
				dst[x], dst[x+1], dst[x+2] = src[x+2], src[x+1], src[x]
			} else {
				dst[x], dst[x+1], dst[x+2] = src[x], src[x+1], src[x+2]
			}
			dst[x+3] = 255
		}
	}
	return out, nil
}

// ---------- pointer ----------

func (s *wlrScreen) initPointer() {
	s.ptr = s.w.newID(nil)
	if s.vpVer >= 2 { // bound to the captured output, so absolute positions mean this screen's pixels
		s.w.send(s.vpMgr, 2, wb().u32(s.seat).u32(s.output).u32(s.ptr).b, -1)
	} else {
		s.w.send(s.vpMgr, 0, wb().u32(s.seat).u32(s.ptr).b, -1)
	}
}

var rfbToEvdev = [3]uint32{0x110, 0x112, 0x111} // left, middle, right

func (s *wlrScreen) Pointer(x, y int, buttons uint8) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noInput != "" || s.ptr == 0 {
		return
	}
	t := s.now()
	ew, eh := s.lastW, s.lastH
	if ew < 1 || eh < 1 {
		return
	}
	x, y = clamp(x, 0, ew-1), clamp(y, 0, eh-1)
	s.w.send(s.ptr, 1, wb().u32(t).u32(uint32(x)).u32(uint32(y)).u32(uint32(ew)).u32(uint32(eh)).b, -1)
	for bit := 0; bit < 3; bit++ {
		was, is := s.buttons&(1<<bit) != 0, buttons&(1<<bit) != 0
		if was != is {
			st := uint32(0)
			if is {
				st = 1
			}
			s.w.send(s.ptr, 2, wb().u32(t).u32(rfbToEvdev[bit]).u32(st).b, -1)
		}
	}
	// wheel: RFB bits 3 (up), 4 (down), 5 (left), 6 (right) fire once per press
	for bit, d := range [4]struct {
		axis uint32
		dir  float64
	}{{0, -1}, {0, 1}, {1, -1}, {1, 1}} {
		if buttons&(1<<(bit+3)) != 0 && s.buttons&(1<<(bit+3)) == 0 {
			s.w.send(s.ptr, 5, wb().u32(0).b, -1) // axis_source: wheel
			s.w.send(s.ptr, 3, wb().u32(t).u32(d.axis).fixed(d.dir*15).b, -1)
			s.w.send(s.ptr, 7, wb().u32(t).u32(d.axis).fixed(d.dir*15).i32(int32(d.dir)).b, -1)
		}
	}
	s.buttons = buttons & 0x7f
	s.w.send(s.ptr, 4, nil, -1) // frame
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ---------- keyboard ----------

// Keys get a private keymap: one key per keysym the client has sent. The common ones are in it from the start;
// a new one makes a fresh keymap and keyboard, so any character can be typed whatever the host's layout.

const maxKeys = 250 // stay inside the 8-bit keycode range that X clients under Xwayland can address

var modKeys = map[uint32]struct {
	name string
	mod  string
	bit  uint32
}{
	0xffe1: {"Shift_L", "Shift", 1 << 0}, 0xffe2: {"Shift_R", "Shift", 1 << 0},
	0xffe3: {"Control_L", "Control", 1 << 2}, 0xffe4: {"Control_R", "Control", 1 << 2},
	0xffe9: {"Alt_L", "Mod1", 1 << 3}, 0xffea: {"Alt_R", "Mod1", 1 << 3},
	0xffeb: {"Super_L", "Mod4", 1 << 6}, 0xffec: {"Super_R", "Mod4", 1 << 6},
}

func baseKeysyms() []uint32 {
	var l []uint32
	for k := range modKeys {
		l = append(l, k)
	}
	sort.Slice(l, func(i, j int) bool { return l[i] < l[j] })
	for c := uint32(0x20); c <= 0x7e; c++ {
		l = append(l, c)
	}
	l = append(l, 0xff08, 0xff09, 0xff0d, 0xff1b, 0xffff, 0xff50, 0xff51, 0xff52, 0xff53, 0xff54, 0xff55, 0xff56, 0xff57, 0xff63, 0xff67, 0xff61, 0xff13, 0xff14, 0xff7f, 0xfe20, 0xff0a, 0xff8d)
	for c := uint32(0xffbe); c <= 0xffc9; c++ { // F1..F12
		l = append(l, c)
	}
	for c := uint32(0xffaa); c <= 0xffb9; c++ { // keypad * + , - . / 0-9
		l = append(l, c)
	}
	return l
}

func keymapText(syms []uint32) string {
	var kc, sy, mm strings.Builder
	for i, sym := range syms {
		code := i + 9
		fmt.Fprintf(&kc, "<K%d> = %d;\n", i+1, code)
		if m, ok := modKeys[sym]; ok {
			fmt.Fprintf(&sy, "key <K%d> { [ %s ] };\n", i+1, m.name)
			fmt.Fprintf(&mm, "modifier_map %s { <K%d> };\n", m.mod, i+1)
		} else {
			fmt.Fprintf(&sy, "key <K%d> { [ 0x%x ] };\n", i+1, sym)
		}
	}
	return fmt.Sprintf("xkb_keymap {\nxkb_keycodes \"meshpilot\" {\nminimum = 8;\nmaximum = %d;\n%s};\nxkb_types \"meshpilot\" { include \"complete\" };\nxkb_compat \"meshpilot\" { include \"complete\" };\nxkb_symbols \"meshpilot\" {\n%s%s};\n};\n",
		len(syms)+9, kc.String(), sy.String(), mm.String())
}

// initKeyboard (re)creates the virtual keyboard with a keymap for the given symbols.
func (s *wlrScreen) initKeyboard(syms []uint32) {
	old := s.kb
	if old != 0 {
		for sym, key := range s.held { // let go of anything still down on the old keyboard
			s.w.send(old, 1, wb().u32(s.now()).u32(key).u32(0).b, -1)
			delete(s.held, sym)
		}
		s.mods = 0
		s.w.send(old, 3, nil, -1) // destroy
	}
	s.syms, s.index = syms, map[uint32]int{}
	for i, sym := range syms {
		s.index[sym] = i
	}
	text := keymapText(syms) + "\x00"
	f, err := sharedFile(len(text))
	if err == nil {
		_, err = f.WriteAt([]byte(text), 0)
	}
	if err != nil {
		log.Printf("keyboard: %v", err)
		s.noInput = "cannot create the keymap"
		return
	}
	defer f.Close()
	s.kb = s.w.newID(nil)
	s.w.send(s.vk, 0, wb().u32(s.seat).u32(s.kb).b, -1)
	s.w.send(s.kb, 0, wb().u32(1).u32(uint32(len(text))).b, int(f.Fd())) // format 1 = xkb v1
	s.w.roundtrip()
	time.Sleep(150 * time.Millisecond) // let the compositor pass the new keymap on to the focused window
}

func (s *wlrScreen) Key(sym uint32, down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noInput != "" || s.kb == 0 {
		return
	}
	if !down {
		if key, ok := s.held[sym]; ok {
			delete(s.held, sym)
			s.w.send(s.kb, 1, wb().u32(s.now()).u32(key).u32(0).b, -1)
			s.setMods(sym, false)
		}
		return
	}
	if _, already := s.held[sym]; already {
		return
	}
	i, ok := s.index[sym]
	if !ok {
		if len(s.syms) >= maxKeys {
			return
		}
		s.initKeyboard(append(append([]uint32(nil), s.syms...), sym))
		if i, ok = s.index[sym]; !ok {
			return
		}
	}
	key := uint32(i + 1)
	s.held[sym] = key
	s.setMods(sym, true)
	s.w.send(s.kb, 1, wb().u32(s.now()).u32(key).u32(1).b, -1)
}

// setMods tells the compositor which modifiers are down; the shared keymap makes the bit positions standard.
func (s *wlrScreen) setMods(sym uint32, down bool) {
	m, ok := modKeys[sym]
	if !ok {
		return
	}
	held := false
	for h := range s.held {
		if mk, ok := modKeys[h]; ok && mk.bit == m.bit && (h != sym || down) {
			held = true
		}
	}
	if held {
		s.mods |= m.bit
	} else {
		s.mods &^= m.bit
	}
	s.w.send(s.kb, 2, wb().u32(s.mods).u32(0).u32(0).u32(0).b, -1)
}

func (s *wlrScreen) Clipboard(text string) { s.clip.Set(text) }
