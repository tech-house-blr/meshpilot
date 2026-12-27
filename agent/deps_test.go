package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeDeps records what would be run; nothing is ever installed by a test.
func fakeDeps(goos string, have []string, ran *[]string, result error) depsEnv {
	installed := false
	return depsEnv{goos: goos, terminal: true, out: io.Discard,
		look: func(n string) (string, error) {
			for _, h := range have {
				if h == n {
					return n, nil
				}
			}
			return "", os.ErrNotExist
		},
		ffmpeg: func() string {
			if installed {
				return "ffmpeg"
			}
			return ""
		},
		run: func(argv []string) error {
			*ran = append(*ran, strings.Join(argv, " "))
			installed = result == nil
			return result
		}}
}

func TestFFmpegInstallCommands(t *testing.T) {
	for bin, want := range map[string]string{
		"apt-get": "sudo apt-get install -y ffmpeg",
		"dnf":     "sudo dnf install -y ffmpeg-free",
		"pacman":  "sudo pacman -S --needed --noconfirm ffmpeg",
		"zypper":  "sudo zypper --non-interactive install ffmpeg",
	} {
		var ran []string
		if !fakeDeps("linux", []string{bin}, &ran, nil).ensureFFmpeg() || strings.Join(ran, "|") != want {
			t.Errorf("%s: ran %q", bin, ran)
		}
	}
	var ran []string
	if !fakeDeps("windows", []string{"winget"}, &ran, nil).ensureFFmpeg() || len(ran) != 1 ||
		ran[0] != "winget install --id Gyan.FFmpeg --exact --source winget --accept-package-agreements --accept-source-agreements" {
		t.Fatalf("windows: %q", ran)
	}
}

func TestInstallNeedsATerminalForSudoAndSurvivesFailure(t *testing.T) {
	var ran []string
	var out strings.Builder
	e := fakeDeps("linux", []string{"apt-get"}, &ran, nil)
	e.terminal, e.out = false, &out
	if e.ensureFFmpeg() || len(ran) != 0 || !strings.Contains(out.String(), "sudo apt-get install -y ffmpeg") {
		t.Fatalf("without a terminal only print: ran %q, said %q", ran, out.String())
	}
	e = fakeDeps("linux", []string{"apt-get"}, &ran, nil)
	e.root = true
	e.ensureFFmpeg()
	if ran[0] != "apt-get install -y ffmpeg" {
		t.Fatalf("root needs no sudo: %q", ran)
	}
	ran = nil
	if fakeDeps("linux", []string{"apt-get"}, &ran, errors.New("exit status 100")).ensureFFmpeg() || len(ran) != 1 {
		t.Fatal("a failed install is reported, not fatal")
	}
	ran = nil
	if fakeDeps("linux", nil, &ran, nil).ensureFFmpeg() || fakeDeps("windows", nil, &ran, nil).ensureFFmpeg() || len(ran) != 0 {
		t.Fatal("with no package manager nothing runs")
	}
	e = fakeDeps("linux", []string{"apt-get"}, &ran, nil)
	e.ffmpeg = func() string { return "/usr/bin/ffmpeg" }
	if e.ensureFFmpeg() || len(ran) != 0 {
		t.Fatal("nothing to do when ffmpeg is there")
	}
}

func TestLivePackagesAreRetriedOneByOne(t *testing.T) {
	var ran []string
	fakeDeps("linux", []string{"pacman"}, &ran, errors.New("no such package")).ensureLive()
	if len(ran) != 2 { // the whole set, then the check for a remembered password, which fails here
		t.Fatalf("no cached sudo password, so no second prompt: %q", ran)
	}
	ran = nil
	e := fakeDeps("linux", []string{"pacman"}, &ran, errors.New("no such package"))
	e.root = true
	e.ensureLive()
	if len(ran) != 1+len(castPackages["pacman"]) || ran[1] != "pacman -S --needed --noconfirm python-gobject" {
		t.Fatalf("%q", ran)
	}
}

func TestFFmpegIsFoundWhereWingetPutsIt(t *testing.T) {
	local := t.TempDir()
	getenv := func(k string) string {
		if k == "LOCALAPPDATA" {
			return local
		}
		return ""
	}
	missing := func(string) (string, error) { return "", os.ErrNotExist }
	if got := findFFmpeg("windows", missing, getenv); got != "" {
		t.Fatal(got)
	}
	want := filepath.Join(local, "Microsoft", "WinGet", "Packages", "Gyan.FFmpeg_x", "ffmpeg-8.0-full_build", "bin", "ffmpeg.exe")
	if err := os.MkdirAll(filepath.Dir(want), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := findFFmpeg("windows", missing, getenv); got != want {
		t.Fatal(got)
	}
	if findFFmpeg("linux", missing, getenv) != "" {
		t.Fatal("only Windows has winget folders")
	}
}
