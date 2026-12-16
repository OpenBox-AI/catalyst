//go:build !windows

package constraints

import (
	"os"

	"github.com/google/renameio/v2"
)

// atomicWriteFile is hookflow's renameio committer, copied rather than
// imported because this package must not import hookflow. renameio is
// !windows; atomicwrite_windows.go is the other half.
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	t, err := renameio.NewPendingFile(path, renameio.WithStaticPermissions(perm))
	if err != nil {
		return err
	}
	defer t.Cleanup()
	if _, err := t.Write(data); err != nil {
		return err
	}
	return t.CloseAtomicallyReplace()
}
