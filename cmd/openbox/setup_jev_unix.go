//go:build !windows

package main

import (
	"errors"
	"syscall"
)

const jevReadFlags = syscall.O_NONBLOCK | syscall.O_NOFOLLOW

func checkJevSpace(dir string, size int64) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return err
	}
	if uint64(st.Bavail)*uint64(st.Bsize) < uint64(size*2) {
		return errors.New("not enough disk space to download and install Jev")
	}
	return nil
}
