package main

import (
	"bytes"
	"encoding/binary"
	"log"
)

// castBacklog is how many video pictures may wait for a slow client before the agent drops them and carries on
// from the next keyframe, so the picture catches up instead of drifting further behind.
const castBacklog = 24

// maybeStartCast begins pushing live video if the client asked for H.264 and this backend and machine can supply
// it. It tries once per session; if it cannot, the session keeps answering requests the old way.
func (s *session) maybeStartCast(asked bool) {
	vc, ok := s.cap.(videoCaster)
	if !asked || !ok || !castUsable() {
		return
	}
	s.mu.Lock()
	if s.casting || s.castTried {
		s.mu.Unlock()
		return
	}
	s.casting, s.castTried = true, true
	w, h := s.sentW, s.sentH
	s.mu.Unlock()
	go s.runCast(vc, w, h)
}

func (s *session) castEnded(err error) {
	if err != nil {
		log.Printf("%v: live video stopped (%v); falling back", s.conn.RemoteAddr(), err)
	}
	s.mu.Lock()
	s.casting, s.forceFull = false, true
	s.sendCursor = s.wantCursor // the screenshot mode draws the arrow again
	s.mu.Unlock()
}

func (s *session) runCast(vc videoCaster, w, h int) {
	cs, err := vc.StartCast(w, h)
	if err != nil {
		s.castEnded(err)
		return
	}
	defer cs.Close()
	pk := cs.Packets()
	fresh, skipping := true, true // the browser's decoder must start on a keyframe
	for {
		select {
		case <-s.done:
			return
		case p, ok := <-pk:
			if !ok {
				s.castEnded(cs.Err())
				return
			}
			if len(pk) > castBacklog {
				skipping = true
			}
			key := hasIDR(p)
			if skipping && !key {
				continue
			}
			if key && skipping {
				fresh, skipping = true, false
			}
			s.mu.Lock()
			cursor := s.wantCursor && s.sendCursor
			s.mu.Unlock()
			var b bytes.Buffer
			rects := uint16(1)
			if cursor {
				rects = 2
			}
			b.Write([]byte{0, 0})
			binary.Write(&b, binary.BigEndian, rects)
			binary.Write(&b, binary.BigEndian, [4]uint16{0, 0, uint16(w), uint16(h)})
			binary.Write(&b, binary.BigEndian, int32(encH264))
			flags := uint32(0)
			if fresh {
				flags = 1
			}
			binary.Write(&b, binary.BigEndian, uint32(len(p)))
			binary.Write(&b, binary.BigEndian, flags)
			b.Write(p)
			if cursor {
				b.Write(emptyCursorRect())
			}
			if err := s.write(b.Bytes()); err != nil {
				s.conn.Close()
				return
			}
			fresh = false
			if cursor {
				s.mu.Lock()
				s.sendCursor = false
				s.mu.Unlock()
			}
		}
	}
}

// hasIDR reports whether b holds a keyframe (an IDR slice, NAL type 5).
func hasIDR(b []byte) bool {
	for i := 0; i+3 < len(b); {
		j := bytes.Index(b[i:], []byte{0, 0, 1})
		if j < 0 {
			return false
		}
		i += j + 3
		if i >= len(b) {
			return false
		}
		if b[i]&0x1f == 5 {
			return true
		}
	}
	return false
}
