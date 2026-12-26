//go:build !windows && (!darwin || !arm64)

package lms

// These targets use only the CPU scorer.
func jevOverflowSafe() bool { return false }

func jevGPUMemory() (uint64, uint64) { return jevMemory() }
