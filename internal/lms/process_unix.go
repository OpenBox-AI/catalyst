//go:build !windows

package lms

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
)

func platformCheckerTempRoot(dir string) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	// A hook with no TMPDIR cannot name the macOS per-user temp root.
	ok, _ := filepath.Match("/private/var/folders/*/*/T", dir)
	return ok
}

func prepareProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
func killTree(pid int) {
	if pid > 0 {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}

// ownPrivateDir reports whether fi (from Lstat) is a real directory, not a
// link to one, that this user owns and only this user can open.
func ownPrivateDir(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return fi.IsDir() && fi.Mode()&os.ModeSymlink == 0 && fi.Mode().Perm() == 0o700 && ok && int(st.Uid) == os.Getuid()
}
