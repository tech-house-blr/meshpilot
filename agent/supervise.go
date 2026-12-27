package main

import (
	"fmt"
	"strings"
	"time"
)

// On Windows there is no user service manager, so the agent is started at login by a Run key and kept running by a
// small supervisor process, which does what systemd's Restart=always does on Linux.

const restartDelay = 5 * time.Second

// supervise runs the agent again whenever it ends, until stop is closed or it reports a desktop it can never serve.
// run starts the agent and returns its exit status once it has ended.
func supervise(run func() int, stop <-chan struct{}, delay time.Duration) {
	for {
		ended := make(chan int, 1)
		go func() { ended <- run() }()
		select {
		case <-stop:
			return
		case code := <-ended:
			if code == exitUnsupported {
				return
			}
		}
		select {
		case <-stop:
			return
		case <-time.After(delay):
		}
	}
}

// quoteArg quotes one command-line argument the way Windows programs split them.
func quoteArg(a string) string {
	if a != "" && !strings.ContainsAny(a, " \t\"") {
		return a
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for _, r := range a {
		switch r {
		case '\\':
			slashes++
		case '"': // backslashes before a quote are doubled, and the quote is escaped
			b.WriteString(strings.Repeat(`\`, slashes*2+1))
			b.WriteRune(r)
			slashes = 0
		default:
			b.WriteString(strings.Repeat(`\`, slashes))
			b.WriteRune(r)
			slashes = 0
		}
	}
	b.WriteString(strings.Repeat(`\`, slashes*2))
	b.WriteByte('"')
	return b.String()
}

// runCommand is the value written to the Run key: what Windows starts at login.
func runCommand(exe, listen, state string) string {
	return fmt.Sprintf(`"%s" supervise --listen %s --state %s`, exe, quoteArg(listen), quoteArg(state))
}
