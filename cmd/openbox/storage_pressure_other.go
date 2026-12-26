//go:build !darwin && !linux && !windows

package main

func storageUnderPressure() bool { return true }
