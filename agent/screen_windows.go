//go:build windows

package main

import (
	"errors"
	"fmt"
	"log"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Windows backend: GDI BitBlt for the screen (all monitors as one picture), SendInput for mouse and keyboard and
// the Win32 clipboard. It only works inside the user's own unlocked desktop; the lock screen and the UAC prompt are
// on a separate "secure desktop" that an ordinary program can neither see nor control.

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	pSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	pSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	pGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	pGetDC                         = user32.NewProc("GetDC")
	pReleaseDC                     = user32.NewProc("ReleaseDC")
	pSendInput                     = user32.NewProc("SendInput")
	pVkKeyScanW                    = user32.NewProc("VkKeyScanW")
	pMapVirtualKeyW                = user32.NewProc("MapVirtualKeyW")
	pOpenClipboard                 = user32.NewProc("OpenClipboard")
	pCloseClipboard                = user32.NewProc("CloseClipboard")
	pEmptyClipboard                = user32.NewProc("EmptyClipboard")
	pSetClipboardData              = user32.NewProc("SetClipboardData")
	pCreateWindowExW               = user32.NewProc("CreateWindowExW")
	pDestroyWindow                 = user32.NewProc("DestroyWindow")

	pCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	pCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	pSelectObject       = gdi32.NewProc("SelectObject")
	pDeleteObject       = gdi32.NewProc("DeleteObject")
	pDeleteDC           = gdi32.NewProc("DeleteDC")
	pBitBlt             = gdi32.NewProc("BitBlt")
	pGdiFlush           = gdi32.NewProc("GdiFlush")

	pGlobalAlloc   = kernel32.NewProc("GlobalAlloc")
	pGlobalLock    = kernel32.NewProc("GlobalLock")
	pGlobalUnlock  = kernel32.NewProc("GlobalUnlock")
	pGlobalFree    = kernel32.NewProc("GlobalFree")
	pRtlMoveMemory = kernel32.NewProc("RtlMoveMemory")
)

const (
	smSwapButton = 23
	smXVirtual   = 76
	smYVirtual   = 77
	smCXVirtual  = 78
	smCYVirtual  = 79

	dupRetryAfter = 3 * time.Second

	srcCopy = 0x00cc0020

	inputMouse    = 0
	inputKeyboard = 1

	keyExtended = 0x0001
	keyUp       = 0x0002
	keyUnicode  = 0x0004

	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

// The two forms of the Win32 INPUT structure on 64-bit Windows.
type mouseInput struct {
	typ   uint32
	_     uint32
	dx    int32
	dy    int32
	data  int32
	flags uint32
	time  uint32
	_     uint32
	extra uintptr
}

type keyboardInput struct {
	typ   uint32
	_     uint32
	vk    uint16
	scan  uint16
	flags uint32
	time  uint32
	_     uint32
	extra uintptr
	_     [8]byte
}

// Both must be exactly sizeof(INPUT), or SendInput refuses them.
var (
	_ = [1]struct{}{}[unsafe.Sizeof(mouseInput{})-40]
	_ = [1]struct{}{}[unsafe.Sizeof(keyboardInput{})-40]
)

type bitmapInfoHeader struct {
	size                         uint32
	width, height                int32
	planes, bitCount             uint16
	compression, sizeImage       uint32
	xPelsPerMeter, yPelsPerMeter int32
	clrUsed, clrImportant        uint32
}

type winScreen struct {
	capture sync.Mutex // guards the GDI objects below
	memDC   uintptr
	bitmap  uintptr
	bits    unsafe.Pointer
	w, h    int

	dup      *duplicator // Desktop Duplication, or nil while the screen is copied with GDI
	dupRetry time.Time
	last     Frame // what the duplicator last gave

	cursor       sync.Mutex // guards the two below
	cursorHandle uintptr
	cursorShape  *cursorShape

	input   sync.Mutex
	keys    *keyboard
	buttons uint8
}

func metric(i int) int {
	r, _, _ := pGetSystemMetrics.Call(uintptr(i))
	return int(int32(r))
}

// setDPIAware makes Windows report and capture real pixels on scaled displays.
func setDPIAware() {
	if pSetProcessDpiAwarenessContext.Find() == nil {
		if r, _, _ := pSetProcessDpiAwarenessContext.Call(^uintptr(3)); r != 0 { // PER_MONITOR_AWARE_V2 is -4
			return
		}
	}
	pSetProcessDPIAware.Call()
}

func openScreen(kind, display string) (Capturer, Injector, error) {
	if kind != "auto" && kind != "windows" {
		return nil, nil, fmt.Errorf("unknown backend %q (use auto or windows)", kind)
	}
	setDPIAware()
	s := &winScreen{keys: newKeyboard(vkForRune)}
	if _, err := s.Frame(); err != nil {
		return nil, nil, fmt.Errorf("cannot capture the screen (is this the signed-in, unlocked desktop?): %w", err)
	}
	how := "GDI"
	if s.dup != nil {
		how = "Desktop Duplication"
	}
	log.Printf("screen: Windows desktop %dx%d (%s capture)", s.w, s.h, how)
	return s, s, nil
}

// LocalCursor says the captured picture has no pointer in it, so the browser draws one.
func (s *winScreen) LocalCursor() bool { return true }

// Paced says a returned frame is never changed, so the next one can be captured while it is encoded.
func (s *winScreen) Paced() {}

func (s *winScreen) release() {
	s.dropDuplicator()
	if s.memDC != 0 {
		pDeleteDC.Call(s.memDC)
	}
	if s.bitmap != 0 {
		pDeleteObject.Call(s.bitmap)
	}
	s.memDC, s.bitmap, s.bits, s.w, s.h = 0, 0, nil, 0, 0
}

// resize makes a top-down 32-bit bitmap the size of the desktop to copy the screen into.
func (s *winScreen) resize(screen uintptr, w, h int) error {
	s.release()
	dc, _, err := pCreateCompatibleDC.Call(screen)
	if dc == 0 {
		return fmt.Errorf("CreateCompatibleDC: %w", err)
	}
	hdr := bitmapInfoHeader{width: int32(w), height: -int32(h), planes: 1, bitCount: 32}
	hdr.size = uint32(unsafe.Sizeof(hdr))
	var bits unsafe.Pointer
	bm, _, err := pCreateDIBSection.Call(screen, uintptr(unsafe.Pointer(&hdr)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bm == 0 || bits == nil {
		pDeleteDC.Call(dc)
		return fmt.Errorf("CreateDIBSection %dx%d: %w", w, h, err)
	}
	pSelectObject.Call(dc, bm)
	s.memDC, s.bitmap, s.bits, s.w, s.h = dc, bm, bits, w, h
	return nil
}

func (s *winScreen) Frame() (Frame, error) {
	s.capture.Lock()
	defer s.capture.Unlock()
	runtime.LockOSThread() // a screen DC must be released by the thread that got it
	defer runtime.UnlockOSThread()
	x, y, w, h := metric(smXVirtual), metric(smYVirtual), metric(smCXVirtual), metric(smCYVirtual)
	if w < 1 || h < 1 || w > 0xffff || h > 0xffff {
		return Frame{}, fmt.Errorf("unusable desktop size %dx%d", w, h)
	}
	if s.dup != nil && w == s.w && h == s.h && x == s.dup.x && y == s.dup.y {
		changed, err := s.dup.update(unsafe.Slice((*byte)(s.bits), w*h*4), w)
		if err == nil {
			if changed || s.last.Pix == nil {
				s.last = Frame{W: w, H: h, Pix: bgrxToRGBA(unsafe.Slice((*byte)(s.bits), w*h*4))}
			}
			return s.last, nil
		}
		log.Printf("screen: desktop duplication stopped (%v); copying with GDI for now", err)
		s.dropDuplicator()
		s.dupRetry = time.Now().Add(dupRetryAfter)
	}
	screen, _, err := pGetDC.Call(0)
	if screen == 0 {
		return Frame{}, fmt.Errorf("GetDC: %w", err)
	}
	defer pReleaseDC.Call(0, screen)
	if w != s.w || h != s.h {
		if err := s.resize(screen, w, h); err != nil {
			return Frame{}, err
		}
		s.dupRetry = time.Time{}
	}
	// Start duplicating before the GDI copy, so no change falls between the two.
	s.dropDuplicator()
	if time.Now().After(s.dupRetry) {
		d, err := newDuplicator(x, y, w, h)
		if err != nil {
			if s.dupRetry.IsZero() {
				log.Printf("screen: no desktop duplication (%v); copying with GDI", err)
			}
			s.dupRetry = time.Now().Add(dupRetryAfter)
		}
		s.dup = d
	}
	if r, _, err := pBitBlt.Call(s.memDC, 0, 0, uintptr(w), uintptr(h), screen, uintptr(x), uintptr(y), srcCopy); r == 0 {
		s.dropDuplicator()
		return Frame{}, fmt.Errorf("BitBlt: %w", err) // for example while the lock screen or a UAC prompt is up
	}
	pGdiFlush.Call()
	f := Frame{W: w, H: h, Pix: bgrxToRGBA(unsafe.Slice((*byte)(s.bits), w*h*4))}
	s.last = f
	return f, nil
}

func (s *winScreen) dropDuplicator() {
	if s.dup != nil {
		s.dup.close()
		s.dup = nil
	}
}

// vkForRune asks the keyboard layout which key types r, ignoring the Shift state: the browser sends Shift itself.
func vkForRune(r rune) (uint16, bool) {
	if r > 0xffff {
		return 0, false
	}
	v, _, _ := pVkKeyScanW.Call(uintptr(r))
	if int16(v) == -1 {
		return 0, false
	}
	return uint16(v) & 0xff, true
}

// sendInput injects one event. Windows silently drops input aimed at a program running as administrator, and at the
// lock screen and UAC prompts.
func sendInput(p unsafe.Pointer) {
	pSendInput.Call(1, uintptr(p), 40)
}

func (s *winScreen) Pointer(x, y int, buttons uint8) {
	s.input.Lock()
	defer s.input.Unlock()
	w, h := metric(smCXVirtual), metric(smCYVirtual)
	for _, e := range pointerEvents(x, y, w, h, s.buttons, buttons, metric(smSwapButton) != 0) {
		in := mouseInput{typ: inputMouse, dx: e.dx, dy: e.dy, data: e.data, flags: e.flags}
		sendInput(unsafe.Pointer(&in))
	}
	s.buttons = buttons & 0x7f
}

func (s *winScreen) Key(sym uint32, down bool) {
	s.input.Lock()
	defer s.input.Unlock()
	for _, e := range s.keys.translate(sym, down) {
		in := keyboardInput{typ: inputKeyboard, vk: e.vk}
		if e.unicode != 0 {
			in.scan, in.flags = e.unicode, keyUnicode
		} else {
			sc, _, _ := pMapVirtualKeyW.Call(uintptr(e.vk), 0) // some programs read the scan code, not the key
			in.scan = uint16(sc)
		}
		if e.extended {
			in.flags |= keyExtended
		}
		if e.up {
			in.flags |= keyUp
		}
		sendInput(unsafe.Pointer(&in))
	}
}

func (s *winScreen) Clipboard(text string) {
	if err := setClipboard(windowsClipboardText(text)); err != nil {
		log.Printf("clipboard: %v", err)
	}
}

func setClipboard(text []uint16) error {
	runtime.LockOSThread() // the clipboard and its owner window belong to one thread
	defer runtime.UnlockOSThread()
	// EmptyClipboard needs an owner window for SetClipboardData to work, so make a hidden message-only one.
	class, _ := windows.UTF16PtrFromString("STATIC")
	hwnd, _, err := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(class)), 0, 0, 0, 0, 0, 0, ^uintptr(2), 0, 0, 0) // HWND_MESSAGE is -3
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowEx: %w", err)
	}
	defer pDestroyWindow.Call(hwnd)
	opened := false
	for i := 0; i < 10 && !opened; i++ { // another program may hold it for a moment
		r, _, _ := pOpenClipboard.Call(hwnd)
		if opened = r != 0; !opened {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !opened {
		return errors.New("another program is holding the clipboard")
	}
	defer pCloseClipboard.Call()
	pEmptyClipboard.Call()
	size := uintptr(len(text) * 2)
	mem, _, err := pGlobalAlloc.Call(gmemMoveable, size)
	if mem == 0 {
		return fmt.Errorf("GlobalAlloc: %w", err)
	}
	dst, _, err := pGlobalLock.Call(mem)
	if dst == 0 {
		pGlobalFree.Call(mem)
		return fmt.Errorf("GlobalLock: %w", err)
	}
	pRtlMoveMemory.Call(dst, uintptr(unsafe.Pointer(&text[0])), size)
	pGlobalUnlock.Call(mem)
	if r, _, err := pSetClipboardData.Call(cfUnicodeText, mem); r == 0 {
		pGlobalFree.Call(mem) // on success the system owns the memory
		return fmt.Errorf("SetClipboardData: %w", err)
	}
	return nil
}
