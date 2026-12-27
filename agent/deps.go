package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// install-service installs what live pictures need when it is missing: ffmpeg, and on KDE the GStreamer packages.
// It is the only thing in the agent that installs anything (self-update never does), --no-ffmpeg turns it off, and a
// failure only means the screen is sent as screenshots.

// ffmpegPath is where ffmpeg is, or "". winget changes PATH only for programs started afterwards, so on Windows its
// own folders are searched too: a new install works without signing in again.
func ffmpegPath() string { return findFFmpeg(runtime.GOOS, exec.LookPath, os.Getenv) }

func findFFmpeg(goos string, look func(string) (string, error), getenv func(string) string) string {
	if p, err := look("ffmpeg"); err == nil {
		return p
	}
	if goos != "windows" {
		return ""
	}
	var patterns []string
	if local := getenv("LOCALAPPDATA"); local != "" {
		winget := filepath.Join(local, "Microsoft", "WinGet")
		patterns = append(patterns, filepath.Join(winget, "Links", "ffmpeg.exe"),
			filepath.Join(winget, "Packages", "Gyan.FFmpeg*", "*", "bin", "ffmpeg.exe"))
	}
	if files := getenv("ProgramFiles"); files != "" { // a machine-wide winget install
		patterns = append(patterns, filepath.Join(files, "WinGet", "Links", "ffmpeg.exe"),
			filepath.Join(files, "WinGet", "Packages", "Gyan.FFmpeg*", "*", "bin", "ffmpeg.exe"))
	}
	for _, p := range patterns {
		if found, _ := filepath.Glob(p); len(found) > 0 {
			slices.Sort(found)
			return found[len(found)-1]
		}
	}
	return ""
}

var wingetFFmpeg = []string{"winget", "install", "--id", "Gyan.FFmpeg", "--exact", "--source", "winget",
	"--accept-package-agreements", "--accept-source-agreements"}

// linuxManagers are the package managers install-service knows, with the arguments that install without questions.
var linuxManagers = []struct {
	name, bin string
	args      []string
}{
	{"apt", "apt-get", []string{"install", "-y"}},
	{"dnf", "dnf", []string{"install", "-y"}},
	{"pacman", "pacman", []string{"-S", "--needed", "--noconfirm"}},
	{"zypper", "zypper", []string{"--non-interactive", "install"}},
}

type depsEnv struct {
	goos     string
	look     func(string) (string, error)
	ffmpeg   func() string
	root     bool
	terminal bool // somebody is there to type the sudo password
	run      func(argv []string) error
	out      io.Writer
}

// install runs one install command, or prints it when it cannot be run from here. It reports whether it succeeded.
func (e depsEnv) install(argv []string) bool {
	if e.goos != "windows" && !e.root {
		argv = append([]string{"sudo"}, argv...)
	}
	line := strings.Join(argv, " ")
	if e.goos != "windows" && !e.terminal {
		fmt.Fprintf(e.out, "There is no terminal to ask for a password, so run this yourself, then run install-service again:\n  %s\n", line)
		return false
	}
	fmt.Fprintf(e.out, "Running: %s\n", line)
	err := e.run(argv)
	if err != nil {
		fmt.Fprintf(e.out, "That did not work (%v).\n", err)
	}
	return err == nil
}

func (e depsEnv) manager() (name string, argv []string) {
	for _, m := range linuxManagers {
		if _, err := e.look(m.bin); err == nil {
			return m.name, append([]string{m.bin}, m.args...)
		}
	}
	return "", nil
}

// ensureFFmpeg installs ffmpeg if it is missing. It reports whether it installed something.
func (e depsEnv) ensureFFmpeg() bool {
	if e.ffmpeg() != "" {
		return false
	}
	fmt.Fprintln(e.out, "ffmpeg is not installed. It sends the screen as H.264 video, which is much faster than screenshots.")
	var argv []string
	if e.goos == "windows" {
		if _, err := e.look("winget"); err != nil {
			fmt.Fprintf(e.out, "winget was not found. Install ffmpeg yourself (%s), then run install-service again. The screen is sent as screenshots until then.\n", strings.Join(wingetFFmpeg, " "))
			return false
		}
		argv = wingetFFmpeg
	} else {
		name, base := e.manager()
		if base == nil {
			fmt.Fprintln(e.out, "No apt, dnf, pacman or zypper was found. Install ffmpeg yourself; the screen is sent as screenshots until then.")
			return false
		}
		pkg := "ffmpeg"
		if name == "dnf" {
			pkg = "ffmpeg-free" // the name in Fedora's own repositories
		}
		argv = append(base, pkg)
	}
	ok := e.install(argv)
	if ok && e.ffmpeg() == "" {
		fmt.Fprintln(e.out, "ffmpeg still cannot be found.")
		ok = false
	}
	if !ok {
		fmt.Fprintln(e.out, "Setup carries on; the screen is sent as screenshots until ffmpeg is there.")
	}
	return ok
}

// ensureLive installs the packages KDE's live video needs. If they cannot all be installed together, each is tried
// on its own, so one package a distribution does not offer does not block the rest.
func (e depsEnv) ensureLive() bool {
	name, base := e.manager()
	pkgs := castPackages[name]
	if base == nil || pkgs == nil {
		return false // the hint printed afterwards says what is missing
	}
	fmt.Fprintln(e.out, "Packages for live video on KDE are missing.")
	if e.install(append(slices.Clone(base), pkgs...)) {
		return true
	}
	// Retrying asks sudo again for every package, so only do it when the password was accepted and is remembered.
	if !e.terminal || (!e.root && e.run([]string{"sudo", "-n", "true"}) != nil) {
		return false
	}
	installed := false
	for _, p := range pkgs {
		installed = e.install(append(slices.Clone(base), p)) || installed
	}
	return installed
}
