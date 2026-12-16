//go:build !windows

package hookflow

import (
	"fmt"
	"os"
	"syscall"
)

// checkPrivate refuses a confirmation file or folder another account owns.
func checkPrivate(path string, fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot tell who owns %s", path)
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to another account", path)
	}
	return nil
}
