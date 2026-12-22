//go:build linux

package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	serviceName   = "meshpilot-agent.service"
	healthTimeout = 60 * time.Second
	healthHold    = 8 * time.Second // ready, then still the same process: not a crash loop
)

type userService struct{ state string }

func (userService) Installed() bool {
	dir, err := unitDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, serviceName))
	return err == nil
}

func (userService) Active() bool {
	return runCmd("systemctl", "--user", "is-active", "--quiet", serviceName) == nil
}

func (s userService) Restart(exe string) error {
	os.Remove(readyPath(s.state))
	// KDE stops trusting a program that was replaced until its desktop entry is registered afresh.
	if onKDE() || haveKwin() {
		removeKwinEntry()
		if _, err := ensureKwinEntry(exe); err != nil {
			return err
		}
		time.Sleep(5 * time.Second)
	}
	runCmd("systemctl", "--user", "reset-failed", serviceName)
	return runCmd("systemctl", "--user", "restart", serviceName)
}

func (s userService) Healthy(version string) bool {
	deadline := time.Now().Add(healthTimeout)
	for time.Now().Before(deadline) {
		if pid := readyPid(s.state, version); pid > 0 {
			time.Sleep(healthHold)
			return s.Active() && readyPid(s.state, version) == pid && syscall.Kill(pid, 0) == nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

func readyPid(state, version string) int {
	b, err := os.ReadFile(readyPath(state))
	f := strings.Fields(string(b))
	if err != nil || len(f) != 2 || f[0] != version {
		return 0
	}
	pid, _ := strconv.Atoi(f[1])
	return pid
}

func canSelfUpdate() bool { return userService{}.Installed() }

// startUpdate runs `update` as its own unit: a child of the agent would be killed by the restart it causes.
// The fixed unit name also keeps a second update from starting beside the first.
func startUpdate(state string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if !canSelfUpdate() {
		return errors.New("the agent is not installed as a service")
	}
	if err := runCmd("systemd-run", "--user", "--collect", "--quiet", "--unit=meshpilot-agent-update", exe, "update", "--state", state); err != nil {
		log.Printf("could not start the update: %v", err)
		return errors.New("could not start the update (one may already be running)")
	}
	return nil
}

func updateCommand(args []string) {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	state := fs.String("state", defaultStateDir(), "folder holding the agent's identity")
	base := fs.String("base", releaseBase, "where to download the release from (it must still be signed)")
	fs.Parse(args)
	exe, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(*state, 0o700); err != nil {
		log.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(*state, "update.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		log.Fatal("another update is running")
	}
	st := runUpdate(*base, releaseKey, version, exe, *state, userService{*state})
	fmt.Println(strings.TrimSpace("update: " + st.State + " " + st.Message))
	if st.State == "failed" || st.State == "rolled_back" {
		os.Exit(1)
	}
}
