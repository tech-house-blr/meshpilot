package main

import "encoding/binary"

// localCursor is implemented by a screen backend whose frames carry no pointer. The client then draws one itself
// from a shape the agent sends, at full size and with no lag, which a pointer painted into a scaled-down frame
// cannot match.
type localCursor interface{ LocalCursor() bool }

// An arrow: X is black, o is white, . is clear.
var arrowShape = []string{
	"X...........",
	"XX..........",
	"XoX.........",
	"XooX........",
	"XoooX.......",
	"XooooX......",
	"XoooooX.....",
	"XooooooX....",
	"XoooooooX...",
	"XooooooooX..",
	"XoooooXXXXX.",
	"XooXooX.....",
	"XoX.XooX....",
	"XX..XooX....",
	"X....XooX...",
	".....XooX...",
	"......XooX..",
	"......XooX..",
	".......XX...",
}

// cursorRect is a framebuffer-update rectangle in the RFB cursor pseudo-encoding: the pixels, then a bitmask of
// the pixels that are opaque. The rectangle's position is the hotspot and its size is the shape's size.
func cursorRect(pf pixelFormat) []byte {
	h, w := len(arrowShape), len(arrowShape[0])
	f := Frame{W: w, H: h, Pix: make([]byte, w*h*4)}
	stride := (w + 7) / 8
	mask := make([]byte, stride*h)
	for y, row := range arrowShape {
		for x, c := range row {
			if c == '.' {
				continue
			}
			v := byte(0)
			if c == 'o' {
				v = 255
			}
			p := (y*w + x) * 4
			f.Pix[p], f.Pix[p+1], f.Pix[p+2], f.Pix[p+3] = v, v, v, 255
			mask[y*stride+x/8] |= 0x80 >> (x % 8)
		}
	}
	var b []byte
	b = binary.BigEndian.AppendUint16(b, 0) // hotspot x
	b = binary.BigEndian.AppendUint16(b, 0) // hotspot y
	b = binary.BigEndian.AppendUint16(b, uint16(w))
	b = binary.BigEndian.AppendUint16(b, uint16(h))
	b = binary.BigEndian.AppendUint32(b, uint32(0xffffffff&encCursor))
	b = append(b, encodeRect(f, 0, 0, w, h, pf)...)
	return append(b, mask...)
}

// emptyCursorRect is a cursor shape with no pixels. It tells the client to draw no pointer of its own, which is
// right when the video already carries the real one.
func emptyCursorRect() []byte {
	var b []byte
	b = binary.BigEndian.AppendUint16(b, 0)
	b = binary.BigEndian.AppendUint16(b, 0)
	b = binary.BigEndian.AppendUint16(b, 0)
	b = binary.BigEndian.AppendUint16(b, 0)
	return binary.BigEndian.AppendUint32(b, uint32(0xffffffff&encCursor))
}
