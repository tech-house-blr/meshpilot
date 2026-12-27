//go:build windows

package main

func swapIn(exe, next string) error { return swapAside(exe, next) }

func restorePrev(exe string) error { return restoreAside(exe) }
