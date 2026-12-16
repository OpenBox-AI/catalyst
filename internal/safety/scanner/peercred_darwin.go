//go:build darwin

package scanner

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// peerUID reads the connected peer's uid with LOCAL_PEERCRED.
func peerUID(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return -1, err
	}
	uid := -1
	var inner error
	if err := raw.Control(func(fd uintptr) {
		xu, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if err != nil {
			inner = fmt.Errorf("LOCAL_PEERCRED: %w", err)
			return
		}
		uid = int(xu.Uid)
	}); err != nil {
		return -1, err
	}
	return uid, inner
}

// fileOwner returns a file's owning uid.
func fileOwner(f *os.File) (int, error) {
	fi, err := f.Stat()
	if err != nil {
		return -1, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, errors.New("no stat data")
	}
	return int(st.Uid), nil
}
