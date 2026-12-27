//go:build windows

package main

import "os"

// stateRoot is %LocalAppData%: the agent's private key belongs to this machine and must not follow a roaming profile.
func stateRoot() (string, error) { return os.UserCacheDir() }
