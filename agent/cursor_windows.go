package main

import "unsafe"

var (
	pGetCursorInfo = user32.NewProc("GetCursorInfo")
	pGetIconInfo   = user32.NewProc("GetIconInfo")
	pDrawIconEx    = user32.NewProc("DrawIconEx")
	pGetObjectW    = gdi32.NewProc("GetObjectW")
)

const (
	cursorShowing    = 1
	cursorSuppressed = 2 // touch or pen input: Windows draws no pointer, but the remote one still needs it
	diNormal         = 3
	maxCursorSide    = 126 // browsers ignore pointer images over 128 pixels, and a shape gains a 1 pixel margin
)

type cursorInfo struct {
	size, flags uint32
	cursor      uintptr
	x, y        int32
}

type iconInfo struct {
	icon       int32
	hotX, hotY uint32
	mask       uintptr
	color      uintptr
}

type gdiBitmap struct {
	typ, width, height, widthBytes int32
	planes, bitsPixel              uint16
	bits                           uintptr
}

var hiddenCursor = &cursorShape{}

// Cursor returns the machine's pointer as it looks now, or nil when it cannot be read.
func (s *winScreen) Cursor() *cursorShape {
	s.cursor.Lock()
	defer s.cursor.Unlock()
	ci := cursorInfo{}
	ci.size = uint32(unsafe.Sizeof(ci))
	if r, _, _ := pGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 {
		return s.cursorShape
	}
	if ci.flags&cursorSuppressed == 0 && (ci.flags&cursorShowing == 0 || ci.cursor == 0) {
		return hiddenCursor
	}
	if ci.cursor != s.cursorHandle {
		if c := readCursor(ci.cursor); c != nil {
			s.cursorHandle, s.cursorShape = ci.cursor, c
		}
	}
	return s.cursorShape
}

// readCursor draws the pointer over black and over white, which covers colour, transparent and monochrome ones.
func readCursor(h uintptr) *cursorShape {
	var ii iconInfo
	if r, _, _ := pGetIconInfo.Call(h, uintptr(unsafe.Pointer(&ii))); r == 0 {
		return nil
	}
	defer func() { // GetIconInfo makes copies that are ours to delete
		pDeleteObject.Call(ii.mask)
		if ii.color != 0 {
			pDeleteObject.Call(ii.color)
		}
	}()
	bm := ii.color
	if bm == 0 {
		bm = ii.mask
	}
	var b gdiBitmap
	if r, _, _ := pGetObjectW.Call(bm, unsafe.Sizeof(b), uintptr(unsafe.Pointer(&b))); r == 0 {
		return nil
	}
	w, ht := int(b.width), int(b.height)
	if ii.color == 0 {
		ht /= 2 // a monochrome pointer stacks its two masks in one bitmap
	}
	if w < 1 || ht < 1 || w > 512 || ht > 512 {
		return nil
	}
	hotX, hotY := int(ii.hotX), int(ii.hotY)
	if m := max(w, ht); m > maxCursorSide { // a very large accessibility pointer: draw it smaller
		nw, nh := max(w*maxCursorSide/m, 1), max(ht*maxCursorSide/m, 1)
		hotX, hotY, w, ht = hotX*nw/w, hotY*nh/ht, nw, nh
	}
	dc, _, _ := pCreateCompatibleDC.Call(0)
	if dc == 0 {
		return nil
	}
	defer pDeleteDC.Call(dc)
	hdr := bitmapInfoHeader{width: int32(w), height: -int32(ht), planes: 1, bitCount: 32}
	hdr.size = uint32(unsafe.Sizeof(hdr))
	var bits unsafe.Pointer
	dib, _, _ := pCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&hdr)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if dib == 0 || bits == nil {
		return nil
	}
	old, _, _ := pSelectObject.Call(dc, dib)
	defer func() {
		pSelectObject.Call(dc, old)
		pDeleteObject.Call(dib)
	}()
	px := unsafe.Slice((*byte)(bits), w*ht*4)
	render := func(background byte) []byte {
		for i := range px {
			px[i] = background
		}
		if r, _, _ := pDrawIconEx.Call(dc, 0, 0, h, uintptr(w), uintptr(ht), 0, 0, diNormal); r == 0 {
			return nil
		}
		pGdiFlush.Call()
		return append([]byte(nil), px...)
	}
	black, white := render(0), render(255)
	if black == nil || white == nil {
		return nil
	}
	return shapeFromRenders(black, white, w, ht, hotX, hotY)
}
