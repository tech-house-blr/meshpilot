//go:build linux

package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func listenAt(t *testing.T, dir, name string) {
	l, err := net.Listen("unix", filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
}

func TestFindSessionPrefersWaylandAndSkipsLocks(t *testing.T) {
	run := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", run)
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("DISPLAY", "")
	os.WriteFile(filepath.Join(run, "wayland-0.lock"), nil, 0o600)
	listenAt(t, run, "wayland-1")
	findSession()
	if got := os.Getenv("WAYLAND_DISPLAY"); got != "wayland-1" {
		t.Errorf("WAYLAND_DISPLAY = %q", got)
	}
}

func TestFindSessionFallsBackToX11AndNeverOverrides(t *testing.T) {
	x := t.TempDir()
	old := x11SocketDir
	x11SocketDir = x
	defer func() { x11SocketDir = old }()
	listenAt(t, x, "X7")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("DISPLAY", "")
	findSession()
	if got := os.Getenv("DISPLAY"); got != ":7" {
		t.Errorf("DISPLAY = %q", got)
	}
	listenAt(t, x, "X3")
	t.Setenv("DISPLAY", ":3")
	findSession()
	if got := os.Getenv("DISPLAY"); got != ":3" {
		t.Errorf("an existing DISPLAY was overridden: %q", got)
	}
}

func TestFindSessionIgnoresStaleValues(t *testing.T) {
	run := t.TempDir()
	x := t.TempDir()
	old := x11SocketDir
	x11SocketDir = x
	defer func() { x11SocketDir = old }()
	listenAt(t, run, "wayland-0")
	t.Setenv("XDG_RUNTIME_DIR", run)
	t.Setenv("WAYLAND_DISPLAY", "wayland-1") // left over from an earlier login
	t.Setenv("DISPLAY", ":1")                // no such X socket
	findSession()
	if got := os.Getenv("WAYLAND_DISPLAY"); got != "wayland-0" {
		t.Errorf("WAYLAND_DISPLAY = %q, want wayland-0", got)
	}
}
