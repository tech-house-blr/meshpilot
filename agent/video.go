package main

import (
	"hash/maphash"
	"log"
	"sync"
)

var hashSeed = maphash.MakeSeed()

// videoTile is one vertical strip of the screen with an H.264 stream of its own.
type videoTile struct {
	x, w  int
	enc   frameEncoder
	fresh bool // the next picture is the first of a new stream
	hash  uint64
	sent  bool
	buf   []byte
}

// videoRect is one picture to send, for the strip that starts at x.
type videoRect struct {
	x, w  int
	p     []byte
	fresh bool
}

// splitWidth cuts a screen too wide for the hardware encoder into equal strips it can take, so two monitors side by
// side are still encoded on the graphics card. The browser decodes each strip as a stream of its own and draws it at
// its place, so positions on the screen do not change. It returns one strip when there is nothing to gain.
func splitWidth(kind string, w, h int) []int {
	if kind == "" || kind == "x264" || w <= hwMaxSide || h > hwMaxSide {
		return []int{w}
	}
	n := (w + hwMaxSide - 1) / hwMaxSide
	out := make([]int, n)
	each := (w / n) &^ 15
	for i := range out {
		out[i] = each
	}
	out[n-1] = w - each*(n-1)
	if out[n-1] > hwMaxSide {
		return []int{w}
	}
	return out
}

// h264Strips says how to cut a screen of this size. It is a variable so tests can replace it.
var h264Strips = func(w, h int) []int {
	if w <= hwMaxSide {
		return []int{w} // without finding out which encoder there is
	}
	return splitWidth(h264Kind(), w, h)
}

// cropRect copies the strip that starts at x, w wide, out of f into buf.
func cropRect(buf []byte, f Frame, x, w int) []byte {
	if cap(buf) < w*f.H*4 {
		buf = make([]byte, w*f.H*4)
	}
	buf = buf[:w*f.H*4]
	for y := 0; y < f.H; y++ {
		copy(buf[y*w*4:(y+1)*w*4], f.Pix[(y*f.W+x)*4:])
	}
	return buf
}

// encodeVideo returns the next H.264 pictures of the screen: one for each strip that changed, or for every strip
// when all is set. It returns false when this client gets plain pixels instead: it cannot decode video, or the
// encoder failed (it then stays off for the rest of the session).
func (s *session) encodeVideo(f Frame, all bool) ([]videoRect, bool) {
	s.mu.Lock()
	want := s.wantH264
	s.mu.Unlock()
	if !want {
		return nil, false
	}
	if s.tiles != nil && (s.encW != f.W || s.encH != f.H) {
		s.stopEncoder()
	}
	if s.tiles == nil {
		widths := []int{f.W}
		if !s.noStrips {
			widths = h264Strips(f.W, f.H)
		}
		x := 0
		for _, w := range widths {
			e, err := newH264(w, f.H)
			if err != nil {
				return s.videoFailed(f, all, err)
			}
			s.tiles = append(s.tiles, &videoTile{x: x, w: w, enc: e, fresh: true})
			x += w
		}
		s.encW, s.encH = f.W, f.H
	}
	out := make([]videoRect, len(s.tiles))
	errs := make([]error, len(s.tiles))
	var wg sync.WaitGroup
	for i, t := range s.tiles {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pix := f.Pix
			if t.w != f.W {
				t.buf = cropRect(t.buf, f, t.x, t.w)
				pix = t.buf
				h := maphash.Bytes(hashSeed, pix)
				if t.sent && h == t.hash && !all {
					return
				}
				t.hash = h
			}
			p, err := t.enc.Encode(pix)
			if err != nil {
				errs[i] = err
				return
			}
			out[i] = videoRect{x: t.x, w: t.w, p: p, fresh: t.fresh}
			t.fresh, t.sent = false, true
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return s.videoFailed(f, all, err)
		}
	}
	rects := out[:0]
	for _, r := range out {
		if r.p != nil {
			rects = append(rects, r)
		}
	}
	return rects, true
}

// videoFailed retries a screen that was cut into strips as one picture (for example when the graphics card has no
// encoder session to spare), and otherwise gives up on video.
func (s *session) videoFailed(f Frame, all bool, err error) ([]videoRect, bool) {
	strips := len(s.tiles) > 1 || (!s.noStrips && len(h264Strips(f.W, f.H)) > 1)
	if strips {
		log.Printf("%v: encoding the screen in strips failed (%v); encoding it whole", s.conn.RemoteAddr(), err)
		s.stopEncoder()
		s.noStrips = true
		return s.encodeVideo(f, all)
	}
	s.giveUpOnVideo(err)
	return nil, false
}

func (s *session) giveUpOnVideo(err error) {
	log.Printf("%v: H.264 stopped (%v); sending plain pixels", s.conn.RemoteAddr(), err)
	s.stopEncoder()
	s.mu.Lock()
	s.wantH264, s.forceFull = false, true
	s.mu.Unlock()
}

func (s *session) stopEncoder() {
	for _, t := range s.tiles {
		t.enc.Close()
	}
	s.tiles = nil
}
