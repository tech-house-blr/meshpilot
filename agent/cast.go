package main

import (
	_ "embed"
	"os"
	"os/exec"
	"runtime"
	"strings"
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

// castProbe prints what is missing for live video, and nothing when it is all there.
const castProbe = `import gi
gi.require_version("Gst", "1.0")
from gi.repository import Gst
Gst.init(None)
f = Gst.ElementFactory.find
missing = [n for n in ("pipewiresrc", "h264parse", "videoconvert", "appsink", "queue") if not f(n)]
if not (f("x264enc") or f("vah264enc")):
    missing.append("x264enc or vah264enc")
print(", ".join(missing))
`

var (
	castOnce sync.Once
	castLack string
)

// castMissing says what this machine lacks to turn a PipeWire screen cast into H.264 (Python 3 with GStreamer and
// the PipeWire and encoder plugins), or "" if nothing.
func castMissing() string {
	castOnce.Do(func() {
		if os.Getenv("MESHPILOT_H264") == "off" {
			castLack = "switched off with MESHPILOT_H264=off"
		} else if _, err := exec.LookPath("python3"); err != nil {
			castLack = "python3"
		} else if out, err := exec.Command("python3", "-c", castProbe).Output(); err != nil {
			castLack = "GStreamer for Python (python3-gi)"
		} else {
			castLack = strings.TrimSpace(string(out))
		}
	})
	return castLack
}

// castUsable is a variable so tests can replace it.
var castUsable = func() bool { return castMissing() == "" }

// castPackages are what live video needs, by package manager.
var castPackages = map[string][]string{
	"apt":    {"python3-gi", "gir1.2-gstreamer-1.0", "gstreamer1.0-pipewire", "gstreamer1.0-plugins-base", "gstreamer1.0-plugins-bad", "gstreamer1.0-plugins-ugly"},
	"pacman": {"python-gobject", "gst-plugin-pipewire", "gst-plugins-base", "gst-plugins-bad", "gst-plugins-ugly"},
	"dnf":    {"python3-gobject", "pipewire-gstreamer", "gstreamer1-plugins-base", "gstreamer1-plugins-bad-free", "gstreamer1-plugins-ugly"},
}

// castInstall is the command that installs the live video packages on the distribution described by an
// os-release file, or "" if the distribution is not one we know.
func castInstall(osRelease string) string {
	ids := ""
	for _, line := range strings.Split(osRelease, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok && (k == "ID" || k == "ID_LIKE") {
			ids += " " + strings.Trim(v, `"'`)
		}
	}
	list := func(manager string) string { return strings.Join(castPackages[manager], " ") }
	for _, id := range strings.Fields(ids) {
		switch id {
		case "debian", "ubuntu":
			return "sudo apt install " + list("apt")
		case "arch":
			return "sudo pacman -S --needed " + list("pacman")
		case "fedora":
			return "sudo dnf install " + list("dnf") + " (x264 comes from RPM Fusion)"
		}
	}
	return ""
}

// castHint explains how to get live video when packages are missing.
func castHint() string {
	lack := castMissing()
	if lack == "" {
		return ""
	}
	hint := "missing: " + lack
	rel, _ := os.ReadFile("/etc/os-release")
	if cmd := castInstall(string(rel)); cmd != "" {
		hint += ". Install with: " + cmd + ", then restart the agent"
	}
	return hint
}

// screenMode says how a screen reaches the browser, "live" or "screenshots", and why it is not live.
func screenMode(cap Capturer) (mode, note string) {
	if _, ok := cap.(videoCaster); !ok {
		if runtime.GOOS == "windows" {
			if h264Usable() {
				return "screenshots", "sent as H.264 through ffmpeg"
			}
			return "screenshots", "no ffmpeg with a working H.264 encoder was found, so plain pixels are sent"
		}
		return "screenshots", "live video is available on KDE Plasma only"
	}
	if castUsable() {
		return "live", ""
	}
	return "screenshots", castHint()
}
