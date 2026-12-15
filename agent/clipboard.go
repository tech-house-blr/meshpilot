package main

import (
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// clipboardSetter puts text from the browser on this machine's clipboard. Owning a selection means serving
// paste requests for as long as it is wanted, which needs a long-lived process. The agent hands that to a
// small standard tool when one is installed, and says so in its log when none is.
type clipboardSetter interface{ Set(text string) }

type cmdClipboard struct {
	args []string
	env  []string
}

const maxClipboard = 1 << 20

func (c *cmdClipboard) Set(text string) {
	if len(text) > maxClipboard {
		text = text[:maxClipboard]
	}
	cmd := exec.Command(c.args[0], c.args[1:]...)
	cmd.Env = append(os.Environ(), c.env...)
	cmd.Stdin = strings.NewReader(text)
	if err := cmd.Run(); err != nil {
		log.Printf("clipboard: %s failed: %v", c.args[0], err)
	}
}

type noClipboard struct{ once sync.Once }

func (n *noClipboard) Set(string) {
	n.once.Do(func() {
		log.Print("clipboard: no helper found (install wl-clipboard, xclip or xsel); text sent from the browser is not applied")
	})
}

// newClipboard picks a helper for the kind of display: "x11" or "wayland".
func newClipboard(kind, display string) clipboardSetter {
	if kind == "wayland" {
		if p, err := exec.LookPath("wl-copy"); err == nil {
			return &cmdClipboard{args: []string{p}, env: []string{"WAYLAND_DISPLAY=" + display}}
		}
		return &noClipboard{}
	}
	env := []string{"DISPLAY=" + display}
	if p, err := exec.LookPath("xclip"); err == nil {
		return &cmdClipboard{args: []string{p, "-selection", "clipboard", "-i"}, env: env}
	}
	if p, err := exec.LookPath("xsel"); err == nil {
		return &cmdClipboard{args: []string{p, "--clipboard", "--input"}, env: env}
	}
	return &noClipboard{}
}
