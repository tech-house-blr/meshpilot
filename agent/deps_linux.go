//go:build linux

package main

import (
	"os"
	"os/exec"
	"strings"
	"sync"
)

// installDeps reports whether it installed anything. The controlling terminal is used rather than standard input,
// which is the script itself under `curl ... | sh`.
var installDeps = func(kde bool) bool {
	if os.Getenv("MESHPILOT_H264") == "off" {
		return false
	}
	e := depsEnv{goos: "linux", look: exec.LookPath, ffmpeg: ffmpegPath, root: os.Geteuid() == 0, out: os.Stdout}
	if tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
		defer tty.Close()
		e.terminal = true
		e.run = func(argv []string) error {
			c := exec.Command(argv[0], argv[1:]...)
			c.Stdin, c.Stdout, c.Stderr = tty, os.Stdout, os.Stderr
			return c.Run()
		}
	}
	installed := e.ensureFFmpeg()
	if kde {
		if lack := castMissing(); lack != "" && !strings.HasPrefix(lack, "switched off") {
			if e.ensureLive() {
				installed = true
				castOnce = sync.Once{} // look again
			}
		}
	}
	return installed
}
