//go:build !windows

package hookflow

import "syscall"

const transientReadErr = syscall.EAGAIN
