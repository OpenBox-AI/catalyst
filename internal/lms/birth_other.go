//go:build !darwin && !linux && !windows

package lms

// A stale journal cannot safely identify an orphan process on this platform.
func processBirth(int) uint64 { return 0 }

func processParent(int) int        { return 0 }
func processExecutable(int) string { return "" }
