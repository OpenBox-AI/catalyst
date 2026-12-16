//go:build unix

package git

import "golang.org/x/sys/unix"

func hookExecutable(path string) bool {
	return unix.Access(path, unix.X_OK) == nil
}
