//go:build !windows

package main

import "os"

func stateRoot() (string, error) { return os.UserConfigDir() }
