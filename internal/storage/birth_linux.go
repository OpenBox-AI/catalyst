package storage

import (
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// Pin the object while reading metadata. Device, inode and even birth time
// can repeat on Linux when a filesystem reuses an inode within a clock tick.
func statIdentAt(dirfd int, path string) (ident, error) {
	fd, err := unix.Openat(dirfd, path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return ident{}, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return ident{}, err
	}
	id := fromStat(&st)
	var sx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_BTIME, &sx); err == nil && sx.Mask&unix.STATX_BTIME != 0 {
		id.Birth = time.Unix(sx.Btime.Sec, int64(sx.Btime.Nsec))
	}
	// Exportable file handles identify an object across renames and inode
	// reuse. Older kernels restrict AT_EMPTY_PATH for unprivileged callers.
	handle, _, err := unix.NameToHandleAt(fd, "", unix.AT_EMPTY_PATH)
	if errors.Is(err, unix.EPERM) || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EACCES) {
		handle, _, err = unix.NameToHandleAt(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", fd), unix.AT_SYMLINK_FOLLOW)
	}
	if err == nil && handle.Size() > 0 {
		id.Generation = fmt.Sprintf("%d:%x", handle.Type(), handle.Bytes())
	}
	return id, nil
}
