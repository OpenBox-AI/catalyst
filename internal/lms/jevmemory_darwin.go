package lms

import (
	"os"

	"golang.org/x/sys/unix"
)

// File-backed pages can be reclaimed. Don't count compressed or anonymous
// inactive pages as headroom, and respect the kernel's pressure indication.
func jevMemory() (total, available uint64) {
	pressure, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level")
	if err != nil || pressure != 1 {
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
	return total, (uint64(free) + uint64(files)) * uint64(os.Getpagesize())
}
