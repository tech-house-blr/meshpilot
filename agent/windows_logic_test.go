package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
	"unicode/utf16"
)

func testKeyboard() *keyboard {
	return newKeyboard(func(r rune) (uint16, bool) {
		if r >= 'a' && r <= 'z' {
			return uint16(r - 'a' + 'A'), true
		}
		return 0, false
	})
}

func TestKeysymRunes(t *testing.T) {
	for sym, want := range map[uint32]rune{
		'a': 'a', 'Z': 'Z', 0xe9: 'é', 0x20ac: '€', 0x6c1: 'а' /* Cyrillic */, 0x7e1: 'α', 0x1000915: 'क', 0x101f600: '😀',
	} {
		if got, ok := keysymRune(sym); !ok || got != want {
			t.Errorf("%#x: got %q %v, want %q", sym, got, ok, want)
		}
	}
	for _, sym := range []uint32{0, 0x1f, 0x7f, 0xff0d, 0xfe03, 0x100d800} {
		if r, ok := keysymRune(sym); ok {
			t.Errorf("%#x should not be a character, got %q", sym, r)
		}
	}
}

func TestWindowsVirtualKeys(t *testing.T) {
	for sym, want := range map[uint32]vkey{
		0xff0d: {0x0d, false}, 0xff8d: {0x0d, true}, 0xffbe: {0x70, false}, 0xffc9: {0x7b, false}, 0xff51: {0x25, true},
		0xff96: {0x25, false}, 0xffff: {0x2e, true}, 0xffe2: {0xa1, false}, 0xffe4: {0xa3, true}, 0xffeb: {0x5b, true}, 0xffb7: {0x67, false},
	} {
		if got, ok := winKey(sym); !ok || got != want {
			t.Errorf("%#x: got %+v %v, want %+v", sym, got, ok, want)
		}
	}
}

func TestCharactersAreTypedAsUnicodeAndShortcutsAsKeys(t *testing.T) {
	k := testKeyboard()
	if got := k.translate('a', true); !reflect.DeepEqual(got, []keyEvent{{unicode: 'a'}}) {
		t.Fatalf("%+v", got)
	}
	if got := k.translate('a', false); !reflect.DeepEqual(got, []keyEvent{{unicode: 'a', up: true}}) {
		t.Fatalf("%+v", got)
	}
	k.translate(0xffe3, true) // Ctrl
	if got := k.translate('c', true); !reflect.DeepEqual(got, []keyEvent{{vk: 'C'}}) {
		t.Fatalf("Ctrl+C: %+v", got)
	}
	k.translate(0xffe3, false) // Ctrl released first: the C key must still be released as a key
	if got := k.translate('c', false); !reflect.DeepEqual(got, []keyEvent{{vk: 'C', up: true}}) {
		t.Fatalf("%+v", got)
	}
	k.translate(0xffe9, true) // Alt, with a character the layout has no key for
	if got := k.translate(0xe9, true); !reflect.DeepEqual(got, []keyEvent{{unicode: 0xe9}}) {
		t.Fatalf("%+v", got)
	}
}

func TestKeyRepeatSurrogatesAndUnknownKeys(t *testing.T) {
	k := testKeyboard()
	first := k.translate(0x101f600, true)
	hi, lo := utf16.EncodeRune('😀')
	if !reflect.DeepEqual(first, []keyEvent{{unicode: uint16(hi)}, {unicode: uint16(lo)}}) {
		t.Fatalf("%+v", first)
	}
	if !reflect.DeepEqual(k.translate(0x101f600, true), first) {
		t.Fatal("auto-repeat must press again")
	}
	if up := k.translate(0x101f600, false); len(up) != 2 || !up[0].up || !up[1].up {
		t.Fatalf("%+v", up)
	}
	if k.translate(0x101f600, false) != nil || k.translate(0xfe03, true) != nil {
		t.Fatal("a release with no press, and AltGr, do nothing")
	}
}

func TestAbsoluteLandsOnTheSamePixel(t *testing.T) {
	for _, size := range []int{800, 1366, 1920, 3840, 7680} {
		for x := 0; x < size; x++ {
			if back := int(int64(absolute(x, size)) * int64(size) / 65536); back != x {
				t.Fatalf("size %d: %d came back as %d", size, x, back)
			}
		}
	}
	if absolute(-5, 100) != 0 || absolute(500, 100) != absolute(99, 100) {
		t.Fatal("out of range positions must be clamped")
	}
}

func TestPointerButtonsAndWheel(t *testing.T) {
	flags := func(before, now uint8, swapped bool) (out []uint32) {
		for _, e := range pointerEvents(1, 1, 100, 100, before, now, swapped)[1:] {
			out = append(out, e.flags)
		}
		return
	}
	if got := flags(0, 1, false); !slices.Equal(got, []uint32{mouseLeftDown}) {
		t.Fatal(got)
	}
	if got := flags(1, 0, true); !slices.Equal(got, []uint32{mouseRightUp}) {
		t.Fatal("swapped buttons:", got)
	}
	if got := flags(0, 4|2, false); !slices.Equal(got, []uint32{mouseMiddleDown, mouseRightDown}) {
		t.Fatal(got)
	}
	ev := pointerEvents(1, 1, 100, 100, 0, 16, false)
	if len(ev) != 2 || ev[1].flags != mouseWheel || ev[1].data != -120 {
		t.Fatalf("wheel down: %+v", ev)
	}
	if len(pointerEvents(1, 1, 100, 100, 16, 16, false)) != 1 {
		t.Fatal("a held wheel bit must not scroll again")
	}
}

func TestWindowsClipboardText(t *testing.T) {
	got := windowsClipboardText("caf\xe9\r\nx\ny\x00z")
	if want := utf16.Encode([]rune("café\r\nx\r\nyz\x00")); !slices.Equal(got, want) {
		t.Fatalf("%q", string(utf16.Decode(got)))
	}
}

func TestSwapAsideAndRestore(t *testing.T) {
	dir := t.TempDir()
	exe, next := filepath.Join(dir, "a.exe"), filepath.Join(dir, "next.exe")
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	want := func(p, s string) {
		if b, err := os.ReadFile(p); err != nil || string(b) != s {
			t.Fatalf("%s holds %q (%v), want %q", p, b, err, s)
		}
	}
	write(exe, "old")
	write(exe+".prev", "older")
	write(next, "new")
	if err := swapAside(exe, next); err != nil {
		t.Fatal(err)
	}
	want(exe, "new")
	want(exe+".prev", "old")
	if err := restoreAside(exe); err != nil {
		t.Fatal(err)
	}
	want(exe, "old")
	want(exe+".failed", "new")
	if err := swapAside(exe, filepath.Join(dir, "missing")); err == nil {
		t.Fatal("swapping in a missing file must fail")
	}
	want(exe, "old") // and leave the old program in place
}

func TestSupervisorRestartsUntilStoppedOrUnsupported(t *testing.T) {
	codes := []int{1, 0, exitUnsupported}
	runs := 0
	supervise(func() int { runs++; return codes[runs-1] }, nil, time.Millisecond)
	if runs != 3 {
		t.Fatalf("ran %d times", runs)
	}
	stop, finished := make(chan struct{}), make(chan struct{})
	go func() {
		supervise(func() int { select {} }, stop, time.Millisecond)
		close(finished)
	}()
	close(stop)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop")
	}
}

func TestRunCommandQuotesPaths(t *testing.T) {
	got := runCommand(`C:\Users\A B\MeshPilot\meshpilot-agent.exe`, "100.64.0.5:5901", `C:\Users\A B\state\`)
	want := `"C:\Users\A B\MeshPilot\meshpilot-agent.exe" supervise --listen 100.64.0.5:5901 --state "C:\Users\A B\state\\"`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestReleaseAssetNames(t *testing.T) {
	if assetName("windows", "amd64") != "meshpilot-agent-windows-amd64.exe" || assetName("linux", "arm64") != "meshpilot-agent-linux-arm64" {
		t.Fatal("names must match the release workflow and scripts/sign_release.py")
	}
}

func TestEncoderChoice(t *testing.T) {
	var tried []string
	got := pickEncoder(encoderKinds("windows"), func(k string) error {
		tried = append(tried, k)
		if k == "amf" {
			return nil
		}
		return os.ErrNotExist
	})
	if got != "amf" || !slices.Equal(tried, []string{"nvenc", "qsv", "amf"}) {
		t.Fatal(got, tried)
	}
	for kind, codec := range map[string]string{"nvenc": "h264_nvenc", "qsv": "h264_qsv", "amf": "h264_amf", "x264": "libx264", "vaapi": "h264_vaapi"} {
		if !slices.Contains(ffmpegArgs(kind, 640, 480), codec) {
			t.Errorf("%s does not use %s", kind, codec)
		}
	}
}
