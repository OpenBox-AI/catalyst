package lms

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var globalMemoryStatusEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

func jevMemory() (uint64, uint64) {
	// MEMORYSTATUSEX, with the trailing pagefile and virtual memory fields unused.
	var status struct {
		Length, Load         uint32
		TotalPhys, AvailPhys uint64
		Other                [5]uint64
	}
	status.Length = uint32(unsafe.Sizeof(status))
	if ok, _, _ := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&status))); ok == 0 {
		return 0, 0
	}
	return status.TotalPhys, status.AvailPhys
}
