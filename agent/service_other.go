//go:build !linux

package main

import "log"

func installServiceCommand(args []string) {
	log.Fatal("install-service is only available on Linux for now")
}
func uninstallCommand(args []string) { log.Fatal("uninstall is only available on Linux for now") }
