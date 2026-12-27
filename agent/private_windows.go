//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// Windows ignores Unix file modes, so privacy comes from the access list: only this user (and the system account)
// may open the file or folder, and nothing is inherited from the folders above.

func currentSID() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}

func restrict(path, inherit string) error {
	sid, err := currentSID()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;%s;FA;;;%s)(A;%s;FA;;;SY)", inherit, sid, inherit))
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("could not restrict %s to this user: %w", path, err)
	}
	return nil
}

func restrictFile(f *os.File) error { return restrict(f.Name(), "") }

// restrictDir also makes what is later created in the folder private.
func restrictDir(dir string) error { return restrict(dir, "OICI") }

func makeExecutable(*os.File) error { return nil }

// hideWindow stops a console program the agent runs from opening a window.
func hideWindow(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}
