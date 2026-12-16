package durablefs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func Rename(from, to string) error {
	return move(from, to, windows.MOVEFILE_REPLACE_EXISTING)
}

// PublishNew requests a same-volume move and leaves an existing file untouched.
func PublishNew(from, to string) error { return move(from, to, 0) }

func move(from, to string, flags uint32) error {
	source, err := PathPointer(from)
	if err != nil {
		return err
	}
	destination, err := PathPointer(to)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(source, destination, flags|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

// Windows has no unprivileged equivalent of POSIX directory fsync.
// Callers sync file contents and use the write-through moves above.
func SyncDir(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("sync target is not a directory")
	}
	return nil
}

// PathPointer passes an absolute path without the legacy MAX_PATH limit.
func PathPointer(path string) (*uint16, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(path, `\\?\`):
	case strings.HasPrefix(path, `\\`):
		path = `\\?\UNC\` + path[2:]
	default:
		path = `\\?\` + path
	}
	return windows.UTF16PtrFromString(path)
}
