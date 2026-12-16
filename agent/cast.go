package main

import (
	_ "embed"
	"os"
	"os/exec"
	"sync"
)

// A screen backend can offer a live video of the screen instead of one screenshot per update. The video comes
// from the compositor already compressed, so it can run at the screen's own frame rate.

// castStream is one running video of the screen.
type castStream interface {
	// Packets delivers each H.264 access unit (Annex B) in order. It is closed when the stream ends.
	Packets() <-chan []byte
	// Err says why the stream ended.
	Err() error
	Close()
}

// videoCaster is implemented by backends that can start a castStream for a screen of the given size.
type videoCaster interface {
	StartCast(w, h int) (castStream, error)
}

//go:embed cast_helper.py
var castHelper string

const castProbe = `import sys, gi
gi.require_version("Gst", "1.0")
from gi.repository import Gst
Gst.init(None)
f = Gst.ElementFactory.find
ok = all(f(n) for n in ("pipewiresrc", "h264parse", "videoconvert", "appsink", "queue")) and (f("x264enc") or f("vah264enc"))
sys.exit(0 if ok else 1)
`

var (
	castOnce sync.Once
	castOK   bool
)

// castUsable says whether this machine can turn a PipeWire screen cast into H.264: Python 3 with GStreamer and
// the PipeWire and encoder plugins. It is a variable so tests can replace it.
var castUsable = func() bool {
	castOnce.Do(func() {
		if os.Getenv("MESHPILOT_H264") == "off" {
			return
		}
		if _, err := exec.LookPath("python3"); err != nil {
			return
		}
		castOK = exec.Command("python3", "-c", castProbe).Run() == nil
	})
	return castOK
}
