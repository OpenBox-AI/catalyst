//go:build !windows

package providerruntime

import (
	"os"

	"golang.org/x/sys/unix"
)

func freeBytes(path string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

func reparsePoint(os.FileInfo) bool { return false }

func isExecutable(info os.FileInfo) bool { return info.Mode().Perm()&0111 != 0 }
