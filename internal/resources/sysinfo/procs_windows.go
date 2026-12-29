package sysinfo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
)

// The Windows calls behind runaway protection. What they answer is judged in wintable.go,
// wincommand.go and winapp.go.

var (
	kernel32     = windows.NewLazySystemDLL("kernel32.dll")
	globalMemory = kernel32.NewProc("GlobalMemoryStatusEx")
	memoryNotice = kernel32.NewProc("CreateMemoryResourceNotification")
)

// listing reads every process on the computer in one call.
func listing() ([]WinRow, error) {
	size := uint32(1 << 20)
	for try := 0; try < 6; try++ {
		buf := make([]uint64, size/8) // aligned for the structures in it
		var need uint32
		err := windows.NtQuerySystemInformation(windows.SystemProcessInformation, unsafe.Pointer(&buf[0]), size, &need)
		if errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) {
			size = (max(need, size) + 256<<10) &^ 7
			continue
		}
		if err != nil {
			return nil, err
		}
		var rows []WinRow
		for at := uintptr(0); ; {
			p := (*windows.SYSTEM_PROCESS_INFORMATION)(unsafe.Add(unsafe.Pointer(&buf[0]), at))
			rows = append(rows, WinRow{PID: int(p.UniqueProcessID), PPID: int(p.InheritedFromUniqueProcessID), Created: uint64(p.CreateTime),
				Session: p.SessionID, Threads: int(p.NumberOfThreads), Name: p.ImageName.String(),
				MemMB: float64(p.PrivatePageCount) / (1 << 20), Written: uint64(p.WriteTransferCount)})
			if p.NextEntryOffset == 0 {
				return rows, nil
			}
			at += uintptr(p.NextEntryOffset)
		}
	}
	return nil, windows.STATUS_INFO_LENGTH_MISMATCH
}

func createdAt(h windows.Handle) (uint64, bool) {
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return 0, false
	}
	return uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime), true
}

// openOwn opens a process of this account.
func openOwn(pid int, access uint32) (h windows.Handle, created uint64, ok bool) {
	if pid <= 4 {
		return 0, 0, false
	}
	h, err := windows.OpenProcess(access|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0, 0, false
	}
	if created, ok = createdAt(h); ok && sameAccount(h) {
		return h, created, true
	}
	windows.CloseHandle(h)
	return 0, 0, false
}

func sameAccount(h windows.Handle) bool {
	var token windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	theirs, err := token.GetTokenUser()
	if err != nil {
		return false
	}
	ours, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && theirs.User.Sid.Equals(ours.User.Sid)
}

var table = newWinTable(func(pid int) (winPin, bool) {
	h, created, ok := openOwn(pid, windows.SYNCHRONIZE)
	if !ok {
		return winPin{}, false
	}
	return winPin{created: created, release: func() { windows.CloseHandle(h) }, exited: func() bool {
		s, err := windows.WaitForSingleObject(h, 0)
		return err == nil && s == windows.WAIT_OBJECT_0
	}}, true
})

func ownSession() (uint32, bool) {
	var s uint32
	err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &s)
	return s, err == nil
}

// KernelTable reads this account's processes. nil means it could not be read.
func KernelTable() []runaway.Proc {
	session, ok := ownSession()
	rows, err := listing()
	if !ok || err != nil {
		return nil
	}
	return table.look(rows, session)
}

// ReleaseTable lets go of the processes that KernelTable holds.
func ReleaseTable() { table.letGo() }

// TracesDetached reports whether a detached process can be traced to the one that started it.
func TracesDetached() bool { return true }

// ProcessID returns the lasting ID of the process that has this PID now, or 0.
func ProcessID(pid int) uint64 {
	created, _ := ProcStartID(pid)
	return winID(created, pid)
}

// ProcStartID is when process pid started: with the PID, it names one process.
func ProcStartID(pid int) (uint64, bool) {
	h, created, ok := openOwn(pid, 0)
	if ok {
		windows.CloseHandle(h)
	}
	return created, ok
}

// Usage is what a process holds in memory (MB) and has written (bytes), as KernelTable last saw it.
func Usage(pid int) (memMB float64, written uint64, ok bool) { return table.usage(pid) }

// End ends the process with this ID, and no other one that has its PID by now.
func End(pid int, id uint64) error {
	return winEnd(pid, id, func(pid int) (uint64, func() error, func(), bool) {
		h, created, ok := openOwn(pid, windows.PROCESS_TERMINATE)
		return created, func() error { return windows.TerminateProcess(h, 1) }, func() { windows.CloseHandle(h) }, ok
	})
}

// ExePath is the program a process runs, from the kernel, or "".
func ExePath(pid int) string {
	h, _, ok := openOwn(pid, 0)
	if !ok {
		return ""
	}
	defer windows.CloseHandle(h)
	return imagePath(h)
}

func imagePath(h windows.Handle) string {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &size) != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

func commandLine(h windows.Handle) string {
	size := uint32(4 << 10)
	for try := 0; try < 3; try++ {
		buf := make([]uint64, size/8)
		var need uint32
		err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&buf[0]), size, &need)
		if err == nil {
			return (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0])).String()
		}
		if need <= size {
			return ""
		}
		size = (need + 7) &^ 7
	}
	return ""
}

// ReadProcInfo reads what a process was started with. Its environment is not read.
func ReadProcInfo(pid int) (ProcInfo, bool) {
	h, _, ok := openOwn(pid, 0)
	if !ok {
		return ProcInfo{}, false
	}
	defer windows.CloseHandle(h)
	return ProcInfo{Argv: WindowsShellArgv(commandLine(h))}, true
}

// ListProcs reads this account's processes with their programs and arguments.
func ListProcs() map[int]*Proc {
	session, ok := ownSession()
	rows, err := listing()
	if !ok || err != nil {
		return nil
	}
	return winProcs(rows, session, func(pid int, created uint64) (string, string, bool) {
		h, now, ok := openOwn(pid, 0)
		if !ok {
			return "", "", false
		}
		defer windows.CloseHandle(h)
		return imagePath(h), commandLine(h), now == created
	})
}

// AppCaller reports whether pid is the Catalyst app.
//
// The folder comes from Windows, not from the environment, which whoever started this program sets.
func AppCaller(procs map[int]*Proc, pid int) bool {
	programs, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	return err == nil && windowsAppCaller(procs, pid, programs)
}

// PeerPID is the process at the other end of a unix socket, when it is of this account; else 0.
func PeerPID(c net.Conn) int {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0
	}
	const getPeerPID = 0x58000100 // SIO_AF_UNIX_GETPEERPID (afunix.h)
	var pid, n uint32
	var inner error
	err = raw.Control(func(fd uintptr) {
		inner = windows.WSAIoctl(windows.Handle(fd), getPeerPID, nil, 0, (*byte)(unsafe.Pointer(&pid)), uint32(unsafe.Sizeof(pid)), &n, nil, 0)
	})
	if err != nil || inner != nil {
		return 0
	}
	if _, ok := ProcStartID(int(pid)); !ok {
		return 0
	}
	return int(pid)
}

// memoryStatus is MEMORYSTATUSEX.
type memoryStatus struct {
	length, load                                                                   uint32
	total, avail, commitLimit, commitAvail, virtualTotal, virtualAvail, extraAvail uint64
}

func readMemory() (m memoryStatus, ok bool) {
	m.length = uint32(unsafe.Sizeof(m))
	r, _, _ := globalMemory.Call(uintptr(unsafe.Pointer(&m)))
	return m, r != 0
}

func lowMemory() bool {
	const lowMemoryResourceNotification = 0
	r, _, _ := memoryNotice.Call(lowMemoryResourceNotification)
	if r == 0 {
		return false
	}
	h := windows.Handle(r)
	defer windows.CloseHandle(h)
	s, err := windows.WaitForSingleObject(h, 0)
	return err == nil && s == windows.WAIT_OBJECT_0
}

// PressureLevel is 1 normal, 2 warning, 4 critical (winPressure).
func PressureLevel() int {
	m, ok := readMemory()
	return winPressure(ok && lowMemory(), m.commitAvail, m.commitLimit)
}

// ReadFast reads the computer's memory.
func ReadFast() MemStats {
	s := MemStats{Thermal: -1, SwapUnread: true}
	m, ok := readMemory()
	if !ok {
		return s
	}
	s.TotalMB, s.AvailableMB = float64(m.total)/(1<<20), float64(m.avail)/(1<<20)
	if m.total > 0 {
		s.FreePercent = int(100 * m.avail / m.total)
	}
	s.PressureLevel = PressureLevel()
	return s
}

// FreeBytes is the free disk space where dir is.
func FreeBytes(dir string) (uint64, bool) {
	if dir = filepath.Clean(dir); !filepath.IsAbs(dir) {
		return 0, false
	}
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, false
	}
	var free uint64
	err = windows.GetDiskFreeSpaceEx(name, &free, nil, nil)
	return free, err == nil
}

// Run runs name with args and ends it when it outlives timeout.
func Run(timeout time.Duration, name string, args ...string) (string, error) {
	return runEnv(timeout, nil, name, args...)
}

// runEnv is Run with env as the child's whole environment; nil inherits.
func runEnv(timeout time.Duration, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.Env = env
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("%s: %w", name, err)
	}
	return out.String(), nil
}
