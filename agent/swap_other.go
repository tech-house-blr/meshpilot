//go:build !windows

package main

import "os"

// swapIn puts next in place of exe in one step and keeps the old program as exe.prev.
func swapIn(exe, next string) error {
	os.Remove(exe + ".prev")
	if err := os.Link(exe, exe+".prev"); err != nil {
		return err
	}
	return os.Rename(next, exe)
}

func restorePrev(exe string) error { return os.Rename(exe+".prev", exe) }
