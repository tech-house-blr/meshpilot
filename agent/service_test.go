//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func fakeSystemctl(t *testing.T) *[]string {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	var calls []string
	old := runCmd
	runCmd = func(name string, args ...string) error {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil
	}
	t.Cleanup(func() { runCmd = old })
	return &calls
}

func TestInstallServiceWritesAUserUnitAndStartsIt(t *testing.T) {
	calls := fakeSystemctl(t)
	path, err := installService("/home/u/.local/bin/meshpilot-agent", "100.64.0.5:5901", "/home/u/.config/meshpilot-agent", true)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	for _, want := range []string{"ExecStart=/home/u/.local/bin/meshpilot-agent --listen 100.64.0.5:5901 --state /home/u/.config/meshpilot-agent", "Restart=always", "RestartPreventExitStatus=78", "WantedBy=default.target"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("unit lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "0.0.0.0") {
		t.Error("unit must not listen on every interface")
	}
	if got := strings.Join(*calls, "|"); got != "systemctl --user daemon-reload|systemctl --user enable --now meshpilot-agent.service" {
		t.Errorf("calls: %s", got)
	}
}

func TestInstallServiceCanEnableWithoutStarting(t *testing.T) {
	calls := fakeSystemctl(t)
	if _, err := installService("/x", "127.0.0.1:1", "/s", false); err != nil {
		t.Fatal(err)
	}
	if got := (*calls)[1]; got != "systemctl --user enable meshpilot-agent.service" {
		t.Errorf("got %s", got)
	}
}

func TestAnUnsupportedDesktopIsNotRetried(t *testing.T) {
	if !strings.Contains(unitText("/x", "127.0.0.1:1", "/s"), "RestartPreventExitStatus="+strconv.Itoa(exitUnsupported)) {
		t.Fatal("the unit must not restart the agent after it reports an unsupported desktop")
	}
}
