//go:build !windows

package main

import (
	"os"
	"os/exec"
)

// restrictFile makes an open file readable and writable by its owner only.
func restrictFile(f *os.File) error { return f.Chmod(0o600) }

// restrictDir has nothing to add here: the folder is created with mode 0700.
func restrictDir(string) error { return nil }

func makeExecutable(f *os.File) error { return f.Chmod(0o755) }

// hideWindow has nothing to do outside Windows.
func hideWindow(*exec.Cmd) {}
