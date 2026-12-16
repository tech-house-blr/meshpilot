//go:build !linux

package main

import "errors"

// Only Linux has a screen backend so far (X11 and Wayland). Other systems can run the agent with --demo.
func openScreen(kind, display string) (Capturer, Injector, error) {
	return nil, nil, errors.New("this system has no screen backend yet (Linux only for now); use --demo to test")
}
