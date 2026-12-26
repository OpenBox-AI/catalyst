//go:build !darwin

package lms

func jevResidentMemory() (uint64, uint64) { return jevGPUMemory() }
