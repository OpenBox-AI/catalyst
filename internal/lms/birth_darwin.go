package lms

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

func processParent(pid int) int {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || info.Proc.P_pid != int32(pid) {
		return 0
	}
	return int(info.Eproc.Ppid)
}

func processExecutable(pid int) string {
	// The proc_pidpath kernel query returns only the executable path, and
	// works in the CGO-disabled desktop sidecar.
	const procInfoCallPIDInfo, procPIDPathInfo = 2, 11
	var path [4 * unix.PathMax]byte // PROC_PIDPATHINFO_MAXSIZE
	_, _, errno := unix.Syscall6(unix.SYS_PROC_INFO, procInfoCallPIDInfo, uintptr(pid),
		procPIDPathInfo, 0, uintptr(unsafe.Pointer(&path[0])), uintptr(len(path)))
	if errno != 0 {
		return ""
	}
	return unix.ByteSliceToString(path[:])
}

func processBirth(pid int) uint64 {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || info.Proc.P_pid != int32(pid) {
		return 0
	}
	t := info.Proc.P_starttime
	return uint64(t.Sec)*1_000_000 + uint64(t.Usec)
}
