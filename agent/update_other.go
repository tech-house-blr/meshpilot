//go:build !linux && !windows

package main

import (
	"errors"
	"log"
)

func canSelfUpdate() bool { return false }
func startUpdate(string) error {
	return errors.New("self-update is only available on Linux and Windows for now")
}
func updateCommand([]string) { log.Fatal("update is only available on Linux and Windows for now") }
