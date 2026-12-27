//go:build linux

package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
)

// The agent has to run inside the logged-in user's graphical session to see the screen, so it is installed as a
// systemd user service. It starts at login and keeps retrying until the desktop is up.

var runCmd = func(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %v: %w: %s", name, args, err, out)
	}
	return nil
}

func unitDir() (string, error) {
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "systemd", "user"), nil
}

func unitText(exe, listen, state string) string {
	return fmt.Sprintf(`[Unit]
Description=MeshPilot agent

[Service]
ExecStart=%s --listen %s --state %s
Restart=always
RestartSec=5
RestartPreventExitStatus=78

[Install]
WantedBy=default.target
`, exe, listen, state)
}

func installService(exe, listen, state string, start bool) (string, error) {
	dir, err := unitDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "meshpilot-agent.service")
	if err := os.WriteFile(path, []byte(unitText(exe, listen, state)), 0o644); err != nil {
		return "", err
	}
	if err := runCmd("systemctl", "--user", "daemon-reload"); err != nil {
		return path, err
	}
	args := []string{"--user", "enable"}
	if start {
		args = append(args, "--now")
	}
	return path, runCmd("systemctl", append(args, "meshpilot-agent.service")...)
}

func installServiceCommand(args []string) {
	fs := flag.NewFlagSet("install-service", flag.ExitOnError)
	listen := fs.String("listen", "", "address to listen on (default: this machine's Tailscale address, port 5901)")
	state := fs.String("state", defaultStateDir(), "folder holding the agent's identity")
	noFFmpeg := fs.Bool("no-ffmpeg", false, "do not install ffmpeg or the live video packages")
	fs.Parse(args)
	own, err := ownAddress(*listen)
	if err != nil {
		log.Fatal(err)
	}
	*listen = own
	exe, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	if onKDE() || haveKwin() {
		if _, err := ensureKwinEntry(exe); err != nil {
			log.Printf("warning: could not write the KDE desktop entry (%v); the screen will not work on KDE until it exists", err)
		}
	}
	installed := !*noFFmpeg && installDeps(onKDE() || haveKwin())
	path, err := installService(exe, *listen, *state, true)
	if err != nil {
		log.Fatalf("could not install the service: %v", err)
	}
	if installed { // an agent that was already running has to start again to see what was installed
		if err := runCmd("systemctl", "--user", "restart", "meshpilot-agent.service"); err != nil {
			log.Printf("warning: %v", err)
		}
	}
	if onKDE() || haveKwin() {
		if hint := castHint(); hint != "" {
			fmt.Printf("Note: without live video the screen is sent as screenshots, which is slower. %s\n", hint)
		}
	}
	fmt.Printf("Service installed (%s). It starts when you log in and keeps trying until the desktop is up.\n", path)
}

// uninstall removes everything this machine holds: the service, the identity and the binary. The server still lists
// the agent until someone revokes it on the Machines page, and the message says so.
func uninstallCommand(args []string) {
	fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
	state := fs.String("state", defaultStateDir(), "folder holding the agent's identity")
	fs.Parse(args)
	var problems []error
	removeKwinEntry()
	if dir, err := unitDir(); err == nil {
		path := filepath.Join(dir, "meshpilot-agent.service")
		if _, err := os.Stat(path); err == nil {
			if err := runCmd("systemctl", "--user", "disable", "--now", "meshpilot-agent.service"); err != nil {
				problems = append(problems, err)
			}
			if err := os.Remove(path); err != nil {
				problems = append(problems, err)
			}
			runCmd("systemctl", "--user", "daemon-reload")
		}
	}
	if err := os.RemoveAll(*state); err != nil {
		problems = append(problems, err)
	}
	if exe, err := os.Executable(); err == nil {
		if err := os.Remove(exe); err != nil && !errors.Is(err, os.ErrNotExist) {
			problems = append(problems, err)
		}
	}
	if len(problems) > 0 {
		log.Fatalf("uninstall finished with problems: %v", errors.Join(problems...))
	}
	fmt.Println("Removed the service, the identity and the program. Revoke this machine on the Machines page so the server stops trusting it.")
}
