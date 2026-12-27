package manager

import (
	"errors"
	"syscall"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
)

// Windows has no signals. A process is ended where macOS and Linux freeze it first: Windows may
// stop this program at any moment, and what it had frozen would then stay frozen for good.
const (
	stopSignal = syscall.SIGKILL
	killSignal = syscall.SIGKILL
)

func signalProcess(int, syscall.Signal) error { return errors.ErrUnsupported }

var endExact = func(p runaway.Proc) error { return sysinfo.End(p.PID, p.ID) }

func releaseTable() { sysinfo.ReleaseTable() }

func freeBytes(dir string) (uint64, bool) { return sysinfo.FreeBytes(dir) }
