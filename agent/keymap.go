package main

// Platform-independent half of Windows input: turning the X11 keysyms and RFB pointer events the browser sends
// into the key and mouse events SendInput takes. It is kept apart from the Windows calls so it is tested anywhere.

// keyEvent is one keyboard event: either a virtual key (vk) or one UTF-16 unit typed as a character (unicode).
type keyEvent struct {
	vk       uint16
	unicode  uint16
	extended bool
	up       bool
}

// Windows virtual-key codes used below.
const (
	vkBack, vkTab, vkReturn, vkPause, vkCapital, vkEscape, vkSpace = 0x08, 0x09, 0x0d, 0x13, 0x14, 0x1b, 0x20
	vkPrior, vkNext, vkEnd, vkHome, vkLeft, vkUp, vkRight, vkDown  = 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27, 0x28
	vkClear, vkSnapshot, vkInsert, vkDelete                        = 0x0c, 0x2c, 0x2d, 0x2e
	vkLWin, vkRWin, vkApps                                         = 0x5b, 0x5c, 0x5d
	vkNumpad0, vkMultiply, vkAdd, vkSeparator, vkSubtract          = 0x60, 0x6a, 0x6b, 0x6c, 0x6d
	vkDecimal, vkDivide, vkF1, vkNumLock, vkScroll                 = 0x6e, 0x6f, 0x70, 0x90, 0x91
	vkLShift, vkRShift, vkLControl, vkRControl, vkLMenu, vkRMenu   = 0xa0, 0xa1, 0xa2, 0xa3, 0xa4, 0xa5
)

type vkey struct {
	vk       uint16
	extended bool // the key is one of the "extended" ones: the right-hand modifiers, the navigation cluster and so on
}

var winKeys = map[uint32]vkey{
	0xff08: {vkBack, false}, 0xff09: {vkTab, false}, 0xfe20: {vkTab, false} /* ISO_Left_Tab */, 0xff0b: {vkClear, false},
	0xff0d: {vkReturn, false}, 0xff13: {vkPause, false}, 0xff14: {vkScroll, false}, 0xff1b: {vkEscape, false},
	0xffff: {vkDelete, true}, 0xff63: {vkInsert, true}, 0xff61: {vkSnapshot, true}, 0xff67: {vkApps, true},
	0xff50: {vkHome, true}, 0xff51: {vkLeft, true}, 0xff52: {vkUp, true}, 0xff53: {vkRight, true}, 0xff54: {vkDown, true},
	0xff55: {vkPrior, true}, 0xff56: {vkNext, true}, 0xff57: {vkEnd, true},
	0xff7f: {vkNumLock, true}, 0xffe5: {vkCapital, false},
	0xffe1: {vkLShift, false}, 0xffe2: {vkRShift, false}, 0xffe3: {vkLControl, false}, 0xffe4: {vkRControl, true},
	0xffe7: {vkLMenu, false} /* Meta_L */, 0xffe8: {vkRMenu, true}, 0xffe9: {vkLMenu, false}, 0xffea: {vkRMenu, true},
	0xffeb: {vkLWin, true}, 0xffec: {vkRWin, true},
	// keypad
	0xff8d: {vkReturn, true}, 0xff95: {vkHome, false}, 0xff96: {vkLeft, false}, 0xff97: {vkUp, false},
	0xff98: {vkRight, false}, 0xff99: {vkDown, false}, 0xff9a: {vkPrior, false}, 0xff9b: {vkNext, false},
	0xff9c: {vkEnd, false}, 0xff9d: {vkClear, false}, 0xff9e: {vkInsert, false}, 0xff9f: {vkDelete, false},
	0xffaa: {vkMultiply, false}, 0xffab: {vkAdd, false}, 0xffac: {vkSeparator, false}, 0xffad: {vkSubtract, false},
	0xffae: {vkDecimal, false}, 0xffaf: {vkDivide, true},
}

// winKey returns the virtual key for a keysym that is a key rather than a character.
func winKey(sym uint32) (vkey, bool) {
	switch {
	case sym >= 0xffbe && sym <= 0xffd5: // F1 to F24
		return vkey{vk: vkF1 + uint16(sym-0xffbe)}, true
	case sym >= 0xffb0 && sym <= 0xffb9:
		return vkey{vk: vkNumpad0 + uint16(sym-0xffb0)}, true
	}
	k, ok := winKeys[sym]
	return k, ok
}

// keysymRune returns the character a keysym stands for.
func keysymRune(sym uint32) (rune, bool) {
	switch {
	case sym >= 0x20 && sym <= 0x7e, sym >= 0xa0 && sym <= 0xff: // Latin-1
		return rune(sym), true
	case sym >= 0x01000100 && sym <= 0x0110ffff: // any other Unicode character
		r := rune(sym - 0x01000000)
		return r, r < 0xd800 || r > 0xdfff
	}
	r, ok := legacyKeysyms[sym]
	return r, ok
}

func isShortcutModifier(vk uint16) bool {
	switch vk {
	case vkLControl, vkRControl, vkLMenu, vkRMenu, vkLWin, vkRWin:
		return true
	}
	return false
}

// keyboard turns keysyms into events and remembers what each one pressed, so that its release matches.
type keyboard struct {
	// vkFor returns the virtual key that types r on the machine's keyboard layout, if there is one.
	vkFor func(r rune) (uint16, bool)
	held  map[uint32][]keyEvent
}

func newKeyboard(vkFor func(rune) (uint16, bool)) *keyboard {
	return &keyboard{vkFor: vkFor, held: map[uint32][]keyEvent{}}
}

func (k *keyboard) shortcut() bool {
	for _, evs := range k.held {
		if len(evs) == 1 && isShortcutModifier(evs[0].vk) {
			return true
		}
	}
	return false
}

// translate returns the events for a keysym going down or up. Characters are typed as Unicode, whatever layout the
// machine uses, except while Ctrl, Alt or the Windows key is held: programs match shortcuts on virtual keys.
// AltGr (ISO_Level3_Shift) is ignored, because the browser already sends the character it composes.
func (k *keyboard) translate(sym uint32, down bool) []keyEvent {
	if !down {
		evs, ok := k.held[sym]
		if !ok {
			return nil
		}
		delete(k.held, sym)
		out := make([]keyEvent, len(evs))
		for i, e := range evs {
			e.up = true
			out[i] = e
		}
		return out
	}
	if evs, ok := k.held[sym]; ok {
		return evs // the browser's auto-repeat: Windows does not repeat injected keys by itself
	}
	var evs []keyEvent
	if s, ok := winKey(sym); ok {
		evs = []keyEvent{{vk: s.vk, extended: s.extended}}
	} else if r, ok := keysymRune(sym); ok {
		if r == ' ' {
			evs = []keyEvent{{vk: vkSpace}}
		} else if k.shortcut() && k.vkFor != nil {
			if vk, ok := k.vkFor(r); ok {
				evs = []keyEvent{{vk: vk}}
			}
		}
		if evs == nil {
			if r > 0xffff { // outside the basic plane: a surrogate pair
				r -= 0x10000
				evs = []keyEvent{{unicode: uint16(0xd800 + (r >> 10))}, {unicode: uint16(0xdc00 + (r & 0x3ff))}}
			} else {
				evs = []keyEvent{{unicode: uint16(r)}}
			}
		}
	} else {
		return nil
	}
	k.held[sym] = evs
	return evs
}

// SendInput mouse flags.
const (
	mouseMove, mouseLeftDown, mouseLeftUp, mouseRightDown, mouseRightUp = 0x0001, 0x0002, 0x0004, 0x0008, 0x0010
	mouseMiddleDown, mouseMiddleUp, mouseWheel, mouseHWheel             = 0x0020, 0x0040, 0x0800, 0x1000
	mouseVirtualDesk, mouseAbsolute                                     = 0x4000, 0x8000
	wheelDelta                                                          = 120
)

type mouseEvent struct {
	dx, dy int32
	data   int32
	flags  uint32
}

// absolute converts a pixel position on a desktop of the given length into SendInput's 0..65535 scale. Windows maps
// n back to the pixel n*size/65536 (rounded down), so this rounds up to land on the same pixel.
func absolute(pos, size int) int32 {
	if size < 1 {
		return 0
	}
	pos = min(max(pos, 0), size-1)
	return int32((int64(pos)*65536 + int64(size) - 1) / int64(size))
}

// pointerEvents turns one RFB pointer report into mouse events. x and y are relative to the top left of the whole
// desktop (all monitors), w and h are its size, before is the button mask last reported, and swapped says the user has
// swapped the mouse buttons, in which case the physical buttons are swapped back so that left stays left.
func pointerEvents(x, y, w, h int, before, buttons uint8, swapped bool) []mouseEvent {
	out := []mouseEvent{{dx: absolute(x, w), dy: absolute(y, h), flags: mouseMove | mouseAbsolute | mouseVirtualDesk}}
	left, right := [2]uint32{mouseLeftDown, mouseLeftUp}, [2]uint32{mouseRightDown, mouseRightUp}
	if swapped {
		left, right = right, left
	}
	for bit, f := range [3][2]uint32{left, {mouseMiddleDown, mouseMiddleUp}, right} {
		was, is := before&(1<<bit) != 0, buttons&(1<<bit) != 0
		switch {
		case is && !was:
			out = append(out, mouseEvent{flags: f[0]})
		case was && !is:
			out = append(out, mouseEvent{flags: f[1]})
		}
	}
	// Bits 3 to 6 are wheel up, down, left and right: one notch each time the bit goes on.
	wheel := [4]mouseEvent{{flags: mouseWheel, data: wheelDelta}, {flags: mouseWheel, data: -wheelDelta},
		{flags: mouseHWheel, data: -wheelDelta}, {flags: mouseHWheel, data: wheelDelta}}
	for i, e := range wheel {
		if bit := uint8(8) << i; buttons&bit != 0 && before&bit == 0 {
			out = append(out, e)
		}
	}
	return out
}
