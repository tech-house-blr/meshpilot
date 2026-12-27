//go:build windows

package main

import (
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// The agent has to run in the signed-in user's desktop session to see the screen, so it is not a Windows service
// (those run in session 0, which has no desktop). It is started at login by the user's own Run key, which needs no
// administrator rights, and a supervisor process restarts it if it ends.

const (
	runKey   = `Software\Microsoft\Windows\CurrentVersion\Run`
	runValue = "MeshPilotAgent"
	maxLog   = 5 << 20
)

// objectName names the mutex and stop event of the supervisor for one state folder.
func objectName(kind, state string) *uint16 {
	abs, err := filepath.Abs(state)
	if err != nil {
		abs = state
	}
	h := sha256.Sum256([]byte(strings.ToLower(abs)))
	p, _ := windows.UTF16PtrFromString(fmt.Sprintf(`Global\meshpilot-agent-%s-%x`, kind, h[:8]))
	return p
}

func supervisorRunning(state string) bool {
	h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, objectName("run", state))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	windows.CloseHandle(h)
	return true
}

// stopSupervisor ends the supervisor and, with it, the agent.
func stopSupervisor(state string) error {
	h, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, objectName("stop", state))
	if err == nil {
		windows.SetEvent(h)
		windows.CloseHandle(h)
	}
	for i := 0; i < 100; i++ {
		if !supervisorRunning(state) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the running agent did not stop")
}

// detach starts a program with no window that outlives this one, outside the supervisor's job.
func detach(exe string, args ...string) error {
	const flags = windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP
	start := func(extra uint32) error {
		c := exec.Command(exe, args...)
		c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags | extra}
		if err := c.Start(); err != nil {
			return err
		}
		return c.Process.Release()
	}
	// Breaking away fails inside a job that does not allow it; then there is nothing of ours to break away from.
	if err := start(windows.CREATE_BREAKAWAY_FROM_JOB); err != nil {
		return start(0)
	}
	return nil
}

func startSupervisor(exe, listen, state string) error {
	return detach(exe, "supervise", "--detached", "--listen", listen, "--state", state)
}

// ownJob puts the supervisor in a job object that ends every process in it when the supervisor exits, so stopping
// it also stops the agent and ffmpeg. An update is started outside the job, so it survives the restart it causes.
func ownJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return 0, err
	}
	return job, windows.AssignProcessToJobObject(job, windows.CurrentProcess())
}

func superviseCommand(args []string) {
	fs := flag.NewFlagSet("supervise", flag.ExitOnError)
	listen := fs.String("listen", "", "address for the agent to listen on")
	state := fs.String("state", defaultStateDir(), "folder holding the agent's identity")
	detached := fs.Bool("detached", false, "already running without a window")
	fs.Parse(args)
	exe, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	if !*detached { // started by the Run key with a console: start again without one, so no window stays open
		if err := startSupervisor(exe, *listen, *state); err != nil {
			log.Fatal(err)
		}
		return
	}
	logPath := filepath.Join(*state, "agent.log")
	if fi, err := os.Stat(logPath); err == nil && fi.Size() > maxLog {
		os.Rename(logPath, logPath+".old")
	}
	out, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	log.SetOutput(out)

	mutex, err := windows.CreateMutex(nil, false, objectName("run", *state))
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) || mutex == 0 {
		return // one is already running
	}
	stopEvent, err := windows.CreateEvent(nil, 1, 0, objectName("stop", *state))
	if stopEvent == 0 {
		log.Fatal(err)
	}
	job, err := ownJob()
	if err != nil {
		log.Printf("warning: no job object (%v); stopping may leave the agent running", err)
	}
	stop := make(chan struct{})
	go func() {
		windows.WaitForSingleObject(stopEvent, windows.INFINITE)
		close(stop)
	}()
	// Programs left over from earlier updates can be deleted once nothing runs them.
	if old, err := filepath.Glob(exe + "*.old-*"); err == nil {
		for _, p := range old {
			os.Remove(p)
		}
	}
	supervise(func() int {
		c := exec.Command(exe, "--listen", *listen, "--state", *state)
		c.Stdout, c.Stderr = out, out
		hideWindow(c)
		err := c.Run()
		log.Printf("agent ended: %v", err)
		return c.ProcessState.ExitCode() // -1 if it never started
	}, stop, restartDelay)
	if job != 0 {
		windows.CloseHandle(job) // ends this process too, with everything it started
	}
}

func platformCommand(name string, args []string) bool {
	if name != "supervise" {
		return false
	}
	superviseCommand(args)
	return true
}

func registeredCommand() (string, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer k.Close()
	v, _, err := k.GetStringValue(runValue)
	return v, err
}

// inDesktopSession says whether this process can start the agent where it will see a screen. Over SSH or from a
// service it runs in session 0, which has none.
func inDesktopSession() bool {
	var id uint32
	return windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &id) == nil && id != 0
}

func installServiceCommand(args []string) {
	fs := flag.NewFlagSet("install-service", flag.ExitOnError)
	listen := fs.String("listen", "", "address to listen on (default: this machine's Tailscale address, port 5901)")
	state := fs.String("state", defaultStateDir(), "folder holding the agent's identity")
	noFFmpeg := fs.Bool("no-ffmpeg", false, "do not install ffmpeg")
	fs.Parse(args)
	own, err := ownAddress(*listen)
	if err != nil {
		log.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	abs, err := filepath.Abs(*state)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		log.Fatal(err)
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		log.Fatalf("could not open the Run key: %v", err)
	}
	defer k.Close()
	if err := k.SetStringValue(runValue, runCommand(exe, own, abs)); err != nil {
		log.Fatalf("could not set the agent to start at login: %v", err)
	}
	if !*noFFmpeg && os.Getenv("MESHPILOT_H264") != "off" {
		depsEnv{goos: "windows", look: exec.LookPath, ffmpeg: ffmpegPath, out: os.Stdout, run: func(argv []string) error {
			c := exec.Command(argv[0], argv[1:]...)
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
			return c.Run()
		}}.ensureFFmpeg()
	}
	if !inDesktopSession() {
		fmt.Println("The agent will start the next time you sign in to the desktop. It was not started now, because this is not a desktop session.")
	} else {
		if err := stopSupervisor(abs); err != nil {
			log.Fatal(err)
		}
		if err := startSupervisor(exe, own, abs); err != nil {
			log.Fatalf("could not start the agent: %v", err)
		}
		fmt.Printf("The agent is running and will start when you sign in. Its log is %s.\n", filepath.Join(abs, "agent.log"))
	}
	_, port, _ := net.SplitHostPort(own)
	fmt.Printf("Windows Firewall may block incoming connections. To allow your tailnet only, run once in an administrator PowerShell:\n"+
		"  New-NetFirewallRule -DisplayName \"Mesh Pilot agent\" -Direction Inbound -Action Allow -Protocol TCP -LocalPort %s -RemoteAddress 100.64.0.0/10 -Program \"%s\"\n", port, exe)
}

func uninstallCommand(args []string) {
	fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
	state := fs.String("state", defaultStateDir(), "folder holding the agent's identity")
	fs.Parse(args)
	var problems []error
	if k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE); err == nil {
		if err := k.DeleteValue(runValue); err != nil && !errors.Is(err, registry.ErrNotExist) {
			problems = append(problems, err)
		}
		k.Close()
	}
	if err := stopSupervisor(*state); err != nil {
		problems = append(problems, err)
	}
	if err := os.RemoveAll(*state); err != nil {
		problems = append(problems, err)
	}
	if exe, err := os.Executable(); err == nil {
		others, _ := filepath.Glob(exe + ".*")
		for _, p := range others {
			os.Remove(p)
		}
		// A running program cannot delete itself; leave a hidden command behind that does it a moment later.
		c := exec.Command("cmd.exe")
		c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW,
			CmdLine: `cmd.exe /d /c ping -n 3 127.0.0.1 >nul & del /f /q "` + exe + `"`}
		if err := c.Start(); err != nil {
			problems = append(problems, err)
		}
	}
	if len(problems) > 0 {
		log.Fatalf("uninstall finished with problems: %v", errors.Join(problems...))
	}
	fmt.Println("Removed the login entry, the identity and the program. Revoke this machine on the Machines page so the server stops trusting it.")
}
