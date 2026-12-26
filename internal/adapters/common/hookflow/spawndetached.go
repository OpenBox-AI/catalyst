package hookflow

import (
	"log"
	"os"
	"os/exec"
	"time"
)

// detachedStart is a seam: tests count the start instead.
var detachedStart = (*exec.Cmd).Start

// SpawnDetached starts `<own binary> args...` in its own session, so it
// outlives the hook, at most once per window: lock is an mtime-debounced
// lockfile shared by every caller of the same job. The child gets no stdin,
// stdout or stderr (a hook's stdout is read by the agent). It never blocks and
// never fails the hook path; it reports whether a child was started.
func SpawnDetached(logger *log.Logger, what, lock string, window time.Duration, args ...string) bool {
	self, ok := selfBinary(logger, "", what)
	if !ok {
		return false
	}
	if !claimWindowLock(logger, lock, window, what) {
		return false
	}
	cmd := exec.Command(self, args...)
	cmd.Env = os.Environ()
	cmd.SysProcAttr = detachAttr()
	if err := detachedStart(cmd); err != nil {
		logger.Printf("%s: spawn failed: %v", what, err)
		_ = os.Remove(lock)
		return false
	}
	// Reap the child so a long-lived caller does not collect zombies.
	go func() { _ = cmd.Wait() }()
	return true
}
