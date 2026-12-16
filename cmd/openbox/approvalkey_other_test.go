//go:build !darwin && !windows

package main

// platformLocalPinPath is where this system keeps the approval public key.
func platformLocalPinPath() string { return platformLocalPin().path }
