//go:build !darwin && !linux

package main

import "fmt"

// The vault is served by the resource lane, which runs on macOS and Linux only.
func (a *app) runVault([]string) int {
	fmt.Fprintln(a.stderr, "openbox vault: not supported on this platform (macOS and Linux only)")
	return exitError
}
