//go:build !windows

package main

func windowsProtectionListenerOwned(string, string, string) bool { return false }
