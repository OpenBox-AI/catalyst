package lms

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	jevKernel                   = windows.NewLazySystemDLL("kernel32.dll")
	jevCreateMemoryNotification = jevKernel.NewProc("CreateMemoryResourceNotification")
	jevQueryMemoryNotification  = jevKernel.NewProc("QueryMemoryResourceNotification")
	jevGetPowerStatus           = jevKernel.NewProc("GetSystemPowerStatus")
)

// Windows does not expose a portable GPU thermal state. Respect battery
// saver and OS low-memory notifications in addition to physical headroom.
func jevOverflowSafe() bool {
	var power struct {
		AC, Flag, Percent, Saver byte
		Remaining, Full          uint32
	}
	ok, _, _ := jevGetPowerStatus.Call(uintptr(unsafe.Pointer(&power)))
	return ok != 0 && power.Saver == 0
}

func jevGPUMemory() (uint64, uint64) {
	handle, _, _ := jevCreateMemoryNotification.Call(0) // LowMemoryResourceNotification
	if handle == 0 {
		return 0, 0
	}
	defer windows.CloseHandle(windows.Handle(handle))
	var low uint32
	ok, _, _ := jevQueryMemoryNotification.Call(handle, uintptr(unsafe.Pointer(&low)))
	if ok == 0 || low != 0 {
		return 0, 0
	}
	return jevMemory()
}
