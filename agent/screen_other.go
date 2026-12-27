//go:build !linux && !windows

package main

import "errors"

// Linux and Windows have screen backends. Other systems can run the agent with --demo.
func openScreen(kind, display string) (Capturer, Injector, error) {
	return nil, nil, errors.New("this system has no screen backend yet (Linux and Windows only); use --demo to test")
}
