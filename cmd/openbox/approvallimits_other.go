//go:build !windows

package main

// uacLetsProgramsRaiseThemselves is the Windows UAC check; no other system
// has UAC.
func uacLetsProgramsRaiseThemselves() bool { return false }
