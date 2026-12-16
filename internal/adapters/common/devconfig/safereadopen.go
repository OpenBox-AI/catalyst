//go:build !windows

package devconfig

import (
	"os"
	"syscall"
)

// readOpenFlags opens without blocking: a FIFO with no writer opens at once
// (and is then refused as not regular) instead of waiting for one.
const readOpenFlags = os.O_RDONLY | syscall.O_NONBLOCK

const noFollowOpenFlags = syscall.O_NOFOLLOW
