package main

import (
	"fmt"
	"os"
	"time"
)

// Windows will not let a running program be overwritten or deleted, but it can be renamed. So there the swap and
// the rollback move the program out of the way first. They are plain file operations, tested on any system.

// clearPath frees name for a rename: it deletes what is there, or moves it aside if it is still running.
func clearPath(name string) error {
	if err := os.Remove(name); err == nil || os.IsNotExist(err) {
		return nil
	}
	return os.Rename(name, fmt.Sprintf("%s.old-%d", name, time.Now().UnixNano()))
}

// swapAside puts next in place of exe, keeping the old program as exe.prev.
func swapAside(exe, next string) error {
	if err := clearPath(exe + ".prev"); err != nil {
		return err
	}
	if err := os.Rename(exe, exe+".prev"); err != nil {
		return err
	}
	if err := os.Rename(next, exe); err != nil {
		if back := os.Rename(exe+".prev", exe); back != nil {
			return fmt.Errorf("%w; the old program is at %s.prev and could not be put back: %v", err, exe, back)
		}
		return err
	}
	return nil
}

// restoreAside puts exe.prev back, moving the failed program out of the way.
func restoreAside(exe string) error {
	if err := clearPath(exe + ".failed"); err != nil {
		return err
	}
	if err := os.Rename(exe, exe+".failed"); err != nil {
		return err
	}
	return os.Rename(exe+".prev", exe)
}
