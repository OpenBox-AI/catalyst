package hookflow

import (
	"bytes"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// osProcess reads a process's parent and kernel command name (p_comm, the
// executable's base name cut to 16 bytes).
var osProcess = readProcess

func readProcess(pid int) (parent int, command string, ok bool) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || info.Proc.P_pid != int32(pid) {
		return 0, "", false
	}
	return int(info.Eproc.Ppid), unix.ByteSliceToString(info.Proc.P_comm[:]), true
}

// osExecutable reads the path a process's executable was started from
// (kern.procargs2: the argument count, then that path), or "" when the
// kernel does not give it, as for another account's process.
var osExecutable = readExecutable

func readExecutable(pid int) string {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(raw) < 5 {
		return ""
	}
	path := raw[4:]
	if i := bytes.IndexByte(path, 0); i >= 0 {
		path = path[:i]
	}
	return string(path)
}

// osExecutableImage is a path that opens a process's executable: the path it
// was started from when that is absolute, "" otherwise (a relative path is
// relative to a working folder the hook cannot read).
var osExecutableImage = func(pid int) string {
	if exe := readExecutable(pid); filepath.IsAbs(exe) {
		return exe
	}
	return ""
}
