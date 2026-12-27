//go:build windows

package main

import (
	"errors"
	"log"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

const (
	healthTimeout = 60 * time.Second
	healthHold    = 8 * time.Second // ready, then still the same process: not a crash loop
)

type loginService struct{ state string }

func newService(state string) service { return loginService{state} }

// Installed reports whether this program is the one set to start at login.
func (loginService) Installed() bool {
	cmd, err := registeredCommand()
	if err != nil {
		return false
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	// An update renames the running program, so compare without the suffixes the swap adds.
	exe = strings.TrimSuffix(strings.TrimSuffix(exe, ".prev"), ".failed")
	return strings.HasPrefix(strings.ToLower(cmd), strings.ToLower(`"`+exe+`"`))
}

func (s loginService) Active() bool { return supervisorRunning(s.state) }

// Restart replaces the running supervisor with one started from the program now at exe, using the address the
// Run key holds.
func (s loginService) Restart(exe string) error {
	cmd, err := registeredCommand()
	if err != nil {
		return err
	}
	argv, err := windows.DecomposeCommandLine(cmd)
	if err != nil {
		return err
	}
	listen := ""
	for i := 1; i+1 < len(argv); i++ {
		if argv[i] == "--listen" {
			listen = argv[i+1]
		}
	}
	if listen == "" {
		return errors.New("the login entry has no --listen address")
	}
	if err := stopSupervisor(s.state); err != nil {
		return err
	}
	os.Remove(readyPath(s.state))
	return startSupervisor(exe, listen, s.state)
}

func (s loginService) Healthy(version string) bool {
	deadline := time.Now().Add(healthTimeout)
	for time.Now().Before(deadline) {
		if pid := readyPid(s.state, version); pid > 0 {
			time.Sleep(healthHold)
			return s.Active() && readyPid(s.state, version) == pid && processAlive(pid)
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	return windows.GetExitCodeProcess(h, &code) == nil && code == 259 // STILL_ACTIVE
}

func lockFile(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
}

func canSelfUpdate() bool { return loginService{}.Installed() }

// startUpdate runs `update` as a process of its own: the restart it causes would end a child of the agent.
func startUpdate(state string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if !canSelfUpdate() {
		return errors.New("the agent is not set to start at login")
	}
	if err := detach(exe, "update", "--state", state); err != nil {
		log.Printf("could not start the update: %v", err)
		return errors.New("could not start the update")
	}
	return nil
}
