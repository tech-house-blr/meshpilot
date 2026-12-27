package main

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const defaultPort = "5901"

// tailscaleIP asks the local Tailscale for this machine's address; a variable so tests can replace it.
var tailscaleIP = func() (string, error) {
	bin := "tailscale"
	if _, err := exec.LookPath(bin); err != nil && runtime.GOOS == "windows" {
		bin = filepath.Join(os.Getenv("ProgramFiles"), "Tailscale", "tailscale.exe")
	}
	cmd := exec.Command(bin, "ip", "-4")
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return firstLine(string(out)), nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// ownAddress is the address the server should use to reach this agent: the given one (with the default port if it
// has none), or this machine's Tailscale address. It never falls back to a wildcard, so a new device is not exposed
// on the local network by accident.
func ownAddress(given string) (string, error) {
	if given == "" {
		ip, err := tailscaleIP()
		if err != nil || net.ParseIP(ip) == nil {
			return "", errors.New("could not find this machine's Tailscale address; install and start Tailscale, or pass the address (for example 100.64.0.5:5901)")
		}
		given = ip
	}
	if _, _, err := net.SplitHostPort(given); err != nil {
		given = net.JoinHostPort(given, defaultPort)
	}
	return given, nil
}
