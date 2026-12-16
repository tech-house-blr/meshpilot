package main

import (
	"errors"
	"testing"
)

func TestOwnAddress(t *testing.T) {
	old := tailscaleIP
	defer func() { tailscaleIP = old }()
	tailscaleIP = func() (string, error) { return "100.64.0.5", nil }
	for given, want := range map[string]string{"": "100.64.0.5:5901", "10.0.0.2": "10.0.0.2:5901", "10.0.0.2:7000": "10.0.0.2:7000"} {
		if got, err := ownAddress(given); err != nil || got != want {
			t.Errorf("ownAddress(%q) = %q, %v; want %q", given, got, err, want)
		}
	}
	tailscaleIP = func() (string, error) { return "", errors.New("not installed") }
	if _, err := ownAddress(""); err == nil {
		t.Error("with no Tailscale and no address it must refuse, not guess")
	}
	tailscaleIP = func() (string, error) { return "not an ip", nil }
	if _, err := ownAddress(""); err == nil {
		t.Error("garbage from tailscale must be refused")
	}
}
