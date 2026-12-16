//go:build linux

package hookflow

import (
	"fmt"
	"os"
	"syscall"
)

func worktreeFileID(_ *os.Root, _ string, info os.FileInfo) (string, int64) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", 0
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino), st.Ctim.Nano()
}
