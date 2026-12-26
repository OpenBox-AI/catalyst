//go:build unix

package fixtureroot

import (
	"os"
	"syscall"
)

func openForInspection(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
