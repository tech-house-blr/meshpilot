//go:build linux

package main

import (
	"errors"
	"fmt"
	"log"
	"os"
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
		switch {
		case os.Getenv("WAYLAND_DISPLAY") != "" || (display != "" && display[0] != ':'):
			kind = "wayland"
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
	case "wayland":
		log.Printf("screen: Wayland (wlroots protocols)")
		s, err = newWlroots(display)
	default:
		return nil, nil, fmt.Errorf("unknown backend %q (use auto, x11 or wayland)", kind)
	}
	if err != nil {
		return nil, nil, err
	}
	return s, s, nil
}
