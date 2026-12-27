//go:build darwin || linux

package manager

import (
	"syscall"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
)

const (
	stopSignal = syscall.SIGSTOP
	killSignal = syscall.SIGKILL
)

func signalProcess(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }

// endExact is not needed here: a signal names a PID.
var endExact func(runaway.Proc) error

// releaseTable has nothing to let go of here: the table keeps no handles.
func releaseTable() {}

func freeBytes(dir string) (uint64, bool) {
	var st syscall.Statfs_t
	if dir == "" || syscall.Statfs(dir, &st) != nil {
		if syscall.Statfs("/", &st) != nil {
			return 0, false
		}
	}
	return uint64(st.Bavail) * uint64(st.Bsize), true
}
