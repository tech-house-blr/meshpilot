//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUsKey(t *testing.T) {
	cases := []struct {
		sym   uint32
		code  uint32
		shift bool
	}{
		{'a', 30, false}, {'A', 30, true}, {'1', 2, false}, {'!', 2, true}, {'z', 44, false}, {'?', 53, true},
		{' ', 57, false}, {'-', 12, false}, {'_', 12, true}, {'[', 26, false}, {'{', 26, true}, {'\\', 43, false},
		{0xff0d, 28, false}, {0xff08, 14, false}, {0xffbe, 59, false}, {0xffc7, 68, false}, {0xffe1, 42, false},
	}
	for _, c := range cases {
		code, shift, ok := usKey(c.sym)
		if !ok || code != c.code || shift != c.shift {
			t.Errorf("usKey(%#x) = %d, %v, %v; want %d, %v", c.sym, code, shift, ok, c.code, c.shift)
		}
	}
	for _, sym := range []uint32{0x0416 /* Cyrillic */, 0x01000000 + 'é', 0} {
		if _, _, ok := usKey(sym); ok {
			t.Errorf("usKey(%#x) should be unsupported", sym)
		}
	}
	// every printable ASCII character must be typeable
	for r := rune(0x20); r < 0x7f; r++ {
		if _, _, ok := usKey(uint32(r)); !ok {
			t.Errorf("%q is not typeable", r)
		}
	}
}

func TestQimageToRGBA(t *testing.T) {
	// two pixels, stride 12 (4 bytes of padding), B,G,R,A order for format 6
	src := []byte{10, 20, 30, 255, 40, 50, 60, 255, 0, 0, 0, 0}
	out, err := qimageToRGBA(src, 2, 1, 12, 6)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{30, 20, 10, 255, 60, 50, 40, 255}
	if string(out) != string(want) {
		t.Errorf("got %v, want %v", out, want)
	}
	if _, err := qimageToRGBA(src, 2, 1, 12, 99); err == nil {
		t.Error("an unknown format must be refused")
	}
}

func TestKwinDesktopEntryIsWrittenOnceAndNamesThePrograms(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	changed, err := ensureKwinEntry("/home/u/.local/bin/meshpilot-agent")
	if err != nil || !changed {
		t.Fatalf("first write: %v, %v", changed, err)
	}
	dir, _ := applicationsDir()
	b, err := os.ReadFile(filepath.Join(dir, kwinDesktopID))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Exec=/home/u/.local/bin/meshpilot-agent\n", "X-KDE-DBUS-Restricted-Interfaces=org.kde.KWin.ScreenShot2", "X-KDE-Wayland-Interfaces=org_kde_kwin_fake_input,zkde_screencast_unstable_v1", "NoDisplay=true"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("entry lacks %q", want)
		}
	}
	if changed, _ := ensureKwinEntry("/home/u/.local/bin/meshpilot-agent"); changed {
		t.Error("an unchanged entry must not be rewritten")
	}
	if changed, _ := ensureKwinEntry("/elsewhere/meshpilot-agent"); !changed {
		t.Error("a moved program must update the entry")
	}
	removeKwinEntry()
	if _, err := os.Stat(filepath.Join(dir, kwinDesktopID)); err == nil {
		t.Error("remove left the entry behind")
	}
}
