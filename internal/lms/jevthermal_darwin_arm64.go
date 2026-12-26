package lms

import (
	"sync"
	"syscall"
	"unsafe"
)

// Thermal pressure, as macOS itself rates it: the level behind ProcessInfo.thermalState and the
// fan of Activity Monitor's "thermal state". It is read from notify(3), the same channel the
// system posts it on, through libSystem with no cgo (the way golang.org/x/sys calls libc): the
// release build has cgo off, and no sysctl carries it on Apple silicon.
//
//	0 nominal · 1 moderate (fair) · 2 heavy (serious: the Mac is slowing itself down)
//	3 trapping · 4 sleeping (critical)

//go:cgo_import_dynamic libc_notify_register_check notify_register_check "/usr/lib/libSystem.B.dylib"
//go:cgo_import_dynamic libc_notify_get_state notify_get_state "/usr/lib/libSystem.B.dylib"

var libc_notify_register_check_trampoline_addr uintptr
var libc_notify_get_state_trampoline_addr uintptr

//go:linkname jevThermalSyscall syscall.syscall
func jevThermalSyscall(fn, a1, a2, a3 uintptr) (r1, r2 uintptr, err syscall.Errno)

const jevThermalNotifyName = "com.apple.system.thermalpressurelevel"

var jevThermal struct {
	once  sync.Once
	token int32
	ok    bool
}

// jevThermalLevel is the machine's thermal pressure now (see above), or -1 when it cannot be read.
func jevThermalLevel() int {
	jevThermal.once.Do(func() {
		name := []byte(jevThermalNotifyName + "\x00")
		r, _, _ := jevThermalSyscall(libc_notify_register_check_trampoline_addr,
			uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Pointer(&jevThermal.token)), 0)
		jevThermal.ok = r == 0 // NOTIFY_STATUS_OK
	})
	if !jevThermal.ok {
		return -1
	}
	var state uint64
	if r, _, _ := jevThermalSyscall(libc_notify_get_state_trampoline_addr,
		uintptr(jevThermal.token), uintptr(unsafe.Pointer(&state)), 0); r != 0 {
		return -1
	}
	return int(min(state, 4))
}

func jevOverflowSafe() bool {
	level := jevThermalLevel()
	return level >= 0 && level < 2
}

func jevGPUMemory() (uint64, uint64) { return jevMemory() }
