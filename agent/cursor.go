package main

import (
	"bytes"
	"encoding/binary"
)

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

// cursorShape is a pointer picture: W*H pixels in R,G,B,A order and the point in it that does the pointing.
// A shape with no pixels is a hidden pointer. Shapes are not changed after they are made.
type cursorShape struct {
	W, H, HotX, HotY int
	Pix              []byte
}

// cursorShaper is a localCursor backend that knows what the machine's pointer looks like now.
type cursorShaper interface{ Cursor() *cursorShape }

var arrowCursor = makeArrow()

func makeArrow() *cursorShape {
	h, w := len(arrowShape), len(arrowShape[0])
	c := &cursorShape{W: w, H: h, Pix: make([]byte, w*h*4)}
	for y, row := range arrowShape {
		for x, ch := range row {
			if ch == '.' {
				continue
			}
			v := byte(0)
			if ch == 'o' {
				v = 255
			}
			p := (y*w + x) * 4
			c.Pix[p], c.Pix[p+1], c.Pix[p+2], c.Pix[p+3] = v, v, v, 255
		}
	}
	return c
}

// cursorNow is the shape the client should be drawing: the machine's own, or an arrow where it cannot be read.
func (s *session) cursorNow() *cursorShape {
	if cs, ok := s.cap.(cursorShaper); ok {
		if c := cs.Cursor(); c != nil {
			return c
		}
	}
	return arrowCursor
}

func (c *cursorShape) equal(o *cursorShape) bool {
	return c == o || c != nil && o != nil && c.W == o.W && c.H == o.H && c.HotX == o.HotX && c.HotY == o.HotY &&
		bytes.Equal(c.Pix, o.Pix)
}

// rect is a framebuffer-update rectangle in the RFB cursor pseudo-encoding: the pixels, then a bitmask of the
// pixels that are opaque. The rectangle's position is the hotspot and its size is the shape's size.
func (c *cursorShape) rect(pf pixelFormat) []byte {
	stride := (c.W + 7) / 8
	mask := make([]byte, stride*c.H)
	for y := 0; y < c.H; y++ {
		for x := 0; x < c.W; x++ {
			if c.Pix[(y*c.W+x)*4+3] >= 128 {
				mask[y*stride+x/8] |= 0x80 >> (x % 8)
			}
		}
	}
	var b []byte
	b = binary.BigEndian.AppendUint16(b, uint16(c.HotX))
	b = binary.BigEndian.AppendUint16(b, uint16(c.HotY))
	b = binary.BigEndian.AppendUint16(b, uint16(c.W))
	b = binary.BigEndian.AppendUint16(b, uint16(c.H))
	b = binary.BigEndian.AppendUint32(b, uint32(0xffffffff&encCursor))
	b = append(b, encodeRect(Frame{W: c.W, H: c.H, Pix: c.Pix}, 0, 0, c.W, c.H, pf)...)
	return append(b, mask...)
}

// shapeFromRenders recovers a pointer from two BGRX drawings of it, one over black and one over white. Where the
// two differ, the difference gives the transparency. Where a pixel is lighter over black than over white, the
// pointer inverts what is under it (the text I-beam): the client cannot do that, so those pixels are drawn black with
// a white edge, which shows on any background.
func shapeFromRenders(black, white []byte, w, h, hotX, hotY int) *cursorShape {
	// One pixel of margin all round leaves room for the edge.
	c := &cursorShape{W: w + 2, H: h + 2, HotX: hotX + 1, HotY: hotY + 1, Pix: make([]byte, (w+2)*(h+2)*4)}
	var inverted []int
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i, o := (y*w+x)*4, ((y+1)*c.W+x+1)*4
			diff := (int(white[i]) - int(black[i]) + int(white[i+1]) - int(black[i+1]) + int(white[i+2]) - int(black[i+2])) / 3
			if diff < -64 {
				c.Pix[o+3] = 255
				inverted = append(inverted, o)
				continue
			}
			a := 255 - max(diff, 0)
			if a < 128 {
				continue
			}
			for k := 0; k < 3; k++ {
				c.Pix[o+k] = byte(min(int(black[i+2-k])*255/a, 255))
			}
			c.Pix[o+3] = 255
		}
	}
	for _, o := range inverted {
		for _, d := range [4]int{-4, 4, -4 * c.W, 4 * c.W} {
			if n := o + d; c.Pix[n+3] == 0 {
				c.Pix[n], c.Pix[n+1], c.Pix[n+2], c.Pix[n+3] = 255, 255, 255, 255
			}
		}
	}
	return c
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
