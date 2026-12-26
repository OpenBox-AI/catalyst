//go:build !windows

package hookflow

import (
	"errors"
	"syscall"
)

func transientRuleRead(err error) bool {
	return errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.EAGAIN)
}
