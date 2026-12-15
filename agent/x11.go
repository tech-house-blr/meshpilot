package main

import (
	"errors"
	"fmt"
	"sync"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

// x11Screen captures the root window and injects input through the XTEST extension. It speaks the X11
// protocol directly (no C libraries), so it also works over an Xwayland display.
type x11Screen struct {
	mu         sync.Mutex
	c          *xgb.Conn
	root       xproto.Window
	rootVisual xproto.Visualid
	minKey     xproto.Keycode
	maxKey     xproto.Keycode
	perKey     int
	syms       []xproto.Keysym // keycode-major table from GetKeyboardMapping
	buttons    uint8
	held       map[uint32]xproto.Keycode // keysym -> keycode currently pressed
	shiftDown  int
	scratch    xproto.Keycode
	clip       clipboardSetter
}

func newX11(display string) (*x11Screen, error) {
	c, err := xgb.NewConnDisplay(display)
	if err != nil {
		return nil, fmt.Errorf("cannot open X display %q: %w", display, err)
	}
	if err := xtest.Init(c); err != nil {
		c.Close()
		return nil, errors.New("the X server has no XTEST extension, so input cannot be injected")
	}
	s := &x11Screen{c: c, held: map[uint32]xproto.Keycode{}, clip: newClipboard("x11", display)}
	info := xproto.Setup(c).DefaultScreen(c)
	s.root, s.rootVisual = info.Root, info.RootVisual
	if err := s.loadKeymap(); err != nil {
		c.Close()
		return nil, err
	}
	if _, err := s.Frame(); err != nil {
		c.Close()
		return nil, err
	}
	return s, nil
}

func (s *x11Screen) Close() { s.c.Close() }

func (s *x11Screen) loadKeymap() error {
	setup := xproto.Setup(s.c)
	s.minKey, s.maxKey = setup.MinKeycode, setup.MaxKeycode
	n := byte(s.maxKey - s.minKey + 1)
	m, err := xproto.GetKeyboardMapping(s.c, s.minKey, n).Reply()
	if err != nil {
		return fmt.Errorf("cannot read the keyboard map: %w", err)
	}
	s.perKey, s.syms = int(m.KeysymsPerKeycode), m.Keysyms
	// a keycode with no symbols at all is free for temporary use (needed for characters the layout lacks)
	s.scratch = 0
	for k := int(s.maxKey); k >= int(s.minKey); k-- {
		empty := true
		for j := 0; j < s.perKey; j++ {
			if s.syms[(k-int(s.minKey))*s.perKey+j] != 0 {
				empty = false
			}
		}
		if empty {
			s.scratch = xproto.Keycode(k)
			break
		}
	}
	return nil
}

func (s *x11Screen) Frame() (Frame, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	geo, err := xproto.GetGeometry(s.c, xproto.Drawable(s.root)).Reply()
	if err != nil {
		return Frame{}, err
	}
	w, h := int(geo.Width), int(geo.Height)
	img, err := xproto.GetImage(s.c, xproto.ImageFormatZPixmap, xproto.Drawable(s.root), 0, 0, geo.Width, geo.Height, 0xffffffff).Reply()
	if err != nil {
		return Frame{}, err
	}
	if len(img.Data) != w*h*4 {
		return Frame{}, fmt.Errorf("unexpected image size %d for %dx%d (only 32-bit screens are supported)", len(img.Data), w, h)
	}
	return Frame{W: w, H: h, Pix: bgrxToRGBA(img.Data)}, nil // little-endian 0x00RRGGBB, the layout of every common X server
}

// bgrxToRGBA converts B,G,R,X bytes into R,G,B,A (alpha forced opaque).
func bgrxToRGBA(in []byte) []byte {
	out := make([]byte, len(in))
	for i := 0; i+3 < len(in); i += 4 {
		out[i], out[i+1], out[i+2], out[i+3] = in[i+2], in[i+1], in[i], 255
	}
	return out
}

func (s *x11Screen) fake(typ byte, detail byte, x, y int16) {
	xtest.FakeInput(s.c, typ, detail, 0, s.root, x, y, 0)
}

// RFB button bit -> X button number: 1 left, 2 middle, 3 right, 4/5 wheel up/down, 6/7 wheel left/right.
var rfbToX = [7]byte{1, 2, 3, 4, 5, 6, 7}

func (s *x11Screen) Pointer(x, y int, buttons uint8) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fake(xproto.MotionNotify, 0, int16(x), int16(y))
	for bit := 0; bit < 7; bit++ {
		was, is := s.buttons&(1<<bit) != 0, buttons&(1<<bit) != 0
		switch {
		case is && !was:
			s.fake(xproto.ButtonPress, rfbToX[bit], 0, 0)
		case was && !is:
			s.fake(xproto.ButtonRelease, rfbToX[bit], 0, 0)
		}
	}
	s.buttons = buttons & 0x7f
	s.c.Sync()
}

// find returns the keycode for a keysym and whether it needs Shift (it is in the second column of the key).
func (s *x11Screen) find(sym uint32) (xproto.Keycode, bool, bool) {
	for k := int(s.minKey); k <= int(s.maxKey); k++ {
		base := (k - int(s.minKey)) * s.perKey
		for j := 0; j < s.perKey && j < 2; j++ {
			if uint32(s.syms[base+j]) == sym {
				return xproto.Keycode(k), j == 1, true
			}
		}
	}
	return 0, false, false
}

func isShift(sym uint32) bool { return sym == 0xffe1 || sym == 0xffe2 }

func (s *x11Screen) Key(sym uint32, down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !down { // release whatever keycode that keysym went down with, even if the layout has changed since
		if kc, ok := s.held[sym]; ok {
			s.fake(xproto.KeyRelease, byte(kc), 0, 0)
			delete(s.held, sym)
			if isShift(sym) && s.shiftDown > 0 {
				s.shiftDown--
			}
			if kc == s.scratch {
				s.setScratch(0)
			}
			s.c.Sync()
		}
		return
	}
	if _, already := s.held[sym]; already {
		return // auto-repeat from the client: the X server repeats on its own
	}
	kc, shifted, ok := s.find(sym)
	if !ok {
		if s.scratch == 0 {
			return
		}
		s.setScratch(sym)
		kc, shifted = s.scratch, false
	}
	if shifted && s.shiftDown == 0 {
		if sk, _, ok := s.find(0xffe1); ok { // the layout wants Shift for this symbol and the client has not pressed it
			s.fake(xproto.KeyPress, byte(sk), 0, 0)
			s.fake(xproto.KeyPress, byte(kc), 0, 0)
			s.fake(xproto.KeyRelease, byte(sk), 0, 0)
			s.held[sym] = kc
			s.c.Sync()
			return
		}
	}
	if isShift(sym) {
		s.shiftDown++
	}
	s.fake(xproto.KeyPress, byte(kc), 0, 0)
	s.held[sym] = kc
	s.c.Sync()
}

// setScratch maps one spare keycode to a symbol (0 clears it again).
func (s *x11Screen) setScratch(sym uint32) {
	syms := make([]xproto.Keysym, s.perKey)
	for i := range syms {
		syms[i] = xproto.Keysym(sym)
	}
	xproto.ChangeKeyboardMapping(s.c, 1, s.scratch, byte(s.perKey), syms)
	s.c.Sync()
}

func (s *x11Screen) Clipboard(text string) { s.clip.Set(text) }
