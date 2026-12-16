//go:build linux

package main

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// screenBackend is a capturer and injector that share one connection to the desktop.
type screenBackend interface {
	Capturer
	Injector
	Close()
}

// openScreen picks the backend for the session the agent runs in. It must run inside the logged-in graphical
// session (a user service), because the desktop only shows its screen to its own user.
func openScreen(kind, display string) (Capturer, Injector, error) {
	if kind == "auto" {
		findSession()
		switch {
		case os.Getenv("WAYLAND_DISPLAY") != "" || (display != "" && display[0] != ':'):
			kind = "wayland"
			if onKDE() {
				kind = "kde"
			}
		case os.Getenv("DISPLAY") != "" || display != "":
			kind = "x11"
		default:
			return nil, nil, errors.New("no graphical session found (neither WAYLAND_DISPLAY nor DISPLAY is set); run the agent inside the desktop session, or use --demo")
		}
	}
	var s screenBackend
	var err error
	switch kind {
	case "x11":
		d := display
		if d == "" {
			d = os.Getenv("DISPLAY")
		}
		log.Printf("screen: X11 display %s", d)
		s, err = newX11(d)
	case "kde":
		log.Printf("screen: KDE Plasma (KWin screenshot and fake input)")
		s, err = newKwin(display)
	case "wayland":
		log.Printf("screen: Wayland (wlroots protocols)")
		s, err = newWlroots(display)
	default:
		return nil, nil, fmt.Errorf("unknown backend %q (use auto, x11, wayland or kde)", kind)
	}
	if err != nil {
		return nil, nil, err
	}
	return s, s, nil
}

// findSession fills in WAYLAND_DISPLAY or DISPLAY when the service manager started the agent before the desktop
// shared them. It only looks at this user's own runtime folder and X sockets, and never overrides what is set.
func findSession() {
	run := os.Getenv("XDG_RUNTIME_DIR")
	if run == "" {
		run = "/run/user/" + strconv.Itoa(os.Getuid())
	}
	// A value left over from an earlier login points at a socket that is gone; treat that as not set.
	if w := os.Getenv("WAYLAND_DISPLAY"); w != "" && !isSocket(filepath.Join(run, w)) && !(filepath.IsAbs(w) && isSocket(w)) {
		os.Unsetenv("WAYLAND_DISPLAY")
	}
	if d := os.Getenv("DISPLAY"); strings.HasPrefix(d, ":") && !isSocket(filepath.Join(x11SocketDir, "X"+strings.SplitN(d[1:], ".", 2)[0])) {
		os.Unsetenv("DISPLAY")
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("DISPLAY") != "" {
		return
	}
	if name := firstSocket(run, "wayland-*"); name != "" {
		os.Setenv("XDG_RUNTIME_DIR", run)
		os.Setenv("WAYLAND_DISPLAY", name)
		log.Printf("screen: found the Wayland session %s", name)
		return
	}
	if name := firstSocket(x11SocketDir, "X*"); name != "" {
		os.Setenv("DISPLAY", ":"+strings.TrimPrefix(name, "X"))
		log.Printf("screen: found the X session %s", os.Getenv("DISPLAY"))
	}
}

var x11SocketDir = "/tmp/.X11-unix"

// firstSocket returns the lowest-numbered socket in dir matching the pattern, skipping lock files.
func firstSocket(dir, pattern string) string {
	m, _ := filepath.Glob(filepath.Join(dir, pattern))
	var names []string
	for _, p := range m {
		if !isSocket(p) {
			continue
		}
		names = append(names, filepath.Base(p))
	}
	sort.Strings(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// isSocket reports whether something is listening on the socket. A file left behind by a crashed server does not count.
func isSocket(p string) bool {
	c, err := net.DialTimeout("unix", p, time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}
