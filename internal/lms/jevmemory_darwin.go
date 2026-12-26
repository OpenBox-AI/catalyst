package lms

import (
	"os"

	"golang.org/x/sys/unix"
)

// File-backed pages can be reclaimed. Don't count compressed or anonymous
// inactive pages as headroom, and respect the kernel's pressure indication.
func jevMemory() (uint64, uint64) { return jevDarwinMemory(false) }

// A warning forbids starting another model. Retain a warm Metal stream
// only while it still has the full steady-state budget. Switching to CPU
// here would load the same weights again into unified memory.
func jevResidentMemory() (uint64, uint64) { return jevDarwinMemory(true) }

func jevDarwinMemory(resident bool) (total, available uint64) {
	pressure, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level")
	if err != nil {
		return 0, 0
	}
	total, _ = unix.SysctlUint64("hw.memsize")
	free, err := unix.SysctlUint32("vm.page_free_count")
	if err != nil {
		return 0, 0
	}
	files, err := unix.SysctlUint32("vm.page_pageable_external_count")
	if err != nil {
		return 0, 0
	}
	available = (uint64(free) + uint64(files)) * uint64(os.Getpagesize())
	return jevDarwinBudget(pressure, total, available, resident)
}

func jevDarwinBudget(pressure uint32, total, available uint64, resident bool) (uint64, uint64) {
	const (
		normal  = 1
		warning = 2
	)
	if pressure == normal || (pressure == warning && resident && jevHasHeadroom(total, available)) {
		return total, available
	}
	return 0, 0
}
