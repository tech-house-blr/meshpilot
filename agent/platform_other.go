//go:build !windows

package main

// platformCommand handles subcommands only one system has; there are none here.
func platformCommand(string, []string) bool { return false }
