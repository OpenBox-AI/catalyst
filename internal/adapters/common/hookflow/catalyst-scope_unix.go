//go:build unix

package hookflow

import (
	"io/fs"
	"syscall"
)

// linkCount is how many names a file has, or 0 when that is unknown.
func linkCount(info fs.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink) //nolint:unconvert // Nlink's width differs by platform
	}
	return 0
}
