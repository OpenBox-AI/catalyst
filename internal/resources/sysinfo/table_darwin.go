package sysinfo

import (
	"bytes"
	"encoding/binary"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
)

const (
	procInfoCallPidInfo = 2
	pidUniqIdentifier   = 17 // PROC_PIDUNIQIDENTIFIERINFO
	zombie              = 5  // SZOMB
)

// uniqueIDs returns the kernel's ID for a process, which is never reused while the computer is
// up, and the ID of the process that started it. The second stays the same after that process
// exits, when the ordinary parent link becomes 1. (It becomes 1 too when a process whose parent
// is gone starts another program.) The call is undocumented: see hasUniqueIDs.
func uniqueIDs(pid int) (id, parent uint64) {
	// struct proc_uniqidentifierinfo: a 16-byte UUID, p_uniqueid, p_puniqueid, 24 bytes more.
	var b [56]byte
	n, _, errno := unix.Syscall6(unix.SYS_PROC_INFO, procInfoCallPidInfo, uintptr(pid), pidUniqIdentifier, 0,
		uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
	if errno != 0 || n < 32 {
		return 0, 0
	}
	return binary.LittleEndian.Uint64(b[16:]), binary.LittleEndian.Uint64(b[24:])
}

// hasUniqueIDs reports whether this kernel answers uniqueIDs as expected. Without it a process
// is named by its start and PID, and its parent is known only while that lives.
var hasUniqueIDs = sync.OnceValue(func() bool {
	id, parent := uniqueIDs(os.Getpid())
	return id != 0 && id != parent
})

// TracesDetached reports whether a detached process can be traced to the one that started it.
func TracesDetached() bool { return hasUniqueIDs() }

// startID names a process by when it started, to the microsecond, and its PID.
func startID(k *unix.KinfoProc) uint64 {
	t := k.Proc.P_starttime
	return (uint64(t.Sec)*1e6+uint64(t.Usec))<<12 | uint64(k.Proc.P_pid)&(1<<12-1)
}

// KernelTable reads this user's processes straight from the kernel, with no command to start: it
// works while the account can start no more. nil means it could not be read.
func KernelTable() []runaway.Proc {
	rows, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	if err != nil {
		return nil
	}
	unique, started := hasUniqueIDs(), map[int]uint64{}
	if !unique {
		for i := range rows {
			started[int(rows[i].Proc.P_pid)] = startID(&rows[i])
		}
	}
	out := make([]runaway.Proc, 0, len(rows))
	for i := range rows {
		pid := int(rows[i].Proc.P_pid)
		if pid <= 1 || rows[i].Proc.P_stat == zombie {
			continue
		}
		id, parent := started[pid], started[int(rows[i].Eproc.Ppid)]
		if unique {
			id, parent = uniqueIDs(pid)
		}
		if id == 0 {
			continue // it exited since
		}
		out = append(out, runaway.Proc{ID: id, Parent: parent, PID: pid, Group: int(rows[i].Eproc.Pgid), Order: id, TTY: terminal(rows[i].Eproc.Tdev),
			Name: commName(rows[i].Proc.P_comm[:])})
	}
	return out
}

// terminal is a controlling terminal's device number, or 0 for none (the kernel says -1).
func terminal(dev int32) int { return max(0, int(dev)) }

// commName ends at the first NUL: what follows is left over from a longer name before it.
func commName(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

// ProcessID returns the lasting ID of the process that has this PID now, or 0.
func ProcessID(pid int) uint64 {
	if hasUniqueIDs() {
		id, _ := uniqueIDs(pid)
		return id
	}
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || k.Proc.P_pid == 0 {
		return 0
	}
	return startID(k)
}

// Usage is what a process holds in memory (MB, as Footprint) and has written to disk (bytes).
func Usage(pid int) (memMB float64, written uint64, ok bool) {
	// proc_pid_rusage(pid, RUSAGE_INFO_V2): a 16-byte UUID, then uint64s. phys_footprint is
	// the 8th, diskio_byteswritten the 18th.
	const (
		procInfoCallPidRusage = 9
		rusageInfoV2          = 2
	)
	var b [16 + 18*8]byte
	_, _, errno := unix.Syscall6(unix.SYS_PROC_INFO, procInfoCallPidRusage, uintptr(pid), rusageInfoV2, 0,
		uintptr(unsafe.Pointer(&b[0])), 0)
	if errno != 0 {
		return 0, 0, false
	}
	return float64(binary.LittleEndian.Uint64(b[16+7*8:])) / (1 << 20), binary.LittleEndian.Uint64(b[16+17*8:]), true
}
