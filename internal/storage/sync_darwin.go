package storage

import (
	"os"

	"golang.org/x/sys/unix"
)

// For ordinary foreground activity, flush the file before rename without
// forcing a device-wide cache flush (F_FULLFSYNC) on every session start.
func syncActivity(f *os.File) error {
	for {
		err := unix.Fsync(int(f.Fd()))
		if err != unix.EINTR {
			return err
		}
	}
}
