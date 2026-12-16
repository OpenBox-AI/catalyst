//go:build !darwin && !windows

package lms

func jevMemory() (uint64, uint64) { return 0, 0 }
