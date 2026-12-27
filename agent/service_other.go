//go:build !linux && !windows

package main

import "log"

func installServiceCommand(args []string) {
	log.Fatal("install-service is only available on Linux and Windows for now")
}
func uninstallCommand(args []string) {
	log.Fatal("uninstall is only available on Linux and Windows for now")
}
