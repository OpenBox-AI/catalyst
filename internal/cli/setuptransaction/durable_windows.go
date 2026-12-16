//go:build windows

package setuptransaction

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// A directory opened with os.Open cannot be flushed on Windows. The caller
// already flushed and closed the replacement file; request a write-through
// move instead of attempting the Unix directory Sync after a successful move.
// The temporary file is on the same volume, so copying is never permitted.
func replaceDurable(source, target string) error {
	from, err := windowsPath(source)
	if err != nil {
		return &os.LinkError{Op: "rename", Old: source, New: target, Err: err}
	}
	to, err := windowsPath(target)
	if err != nil {
		return &os.LinkError{Op: "rename", Old: source, New: target, Err: err}
	}
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return &os.LinkError{Op: "rename", Old: source, New: target, Err: err}
	}
	return nil
}

// Use extended absolute DOS/UNC names so native replacement has the same long
// path support as Go's os package, without relying on the process manifest.
func windowsPath(path string) (*uint16, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	abs = filepath.Clean(abs)
	if !strings.HasPrefix(abs, `\\?\`) && !strings.HasPrefix(abs, `\\.\`) {
		if strings.HasPrefix(abs, `\\`) {
			abs = `\\?\UNC\` + strings.TrimPrefix(abs, `\\`)
		} else {
			abs = `\\?\` + abs
		}
	}
	return windows.UTF16PtrFromString(abs)
}

func removeTemporary(path string) {
	// A failed replacement may leave our own temporary file read-only. Clear
	// only that file's attribute so cleanup never changes the destination.
	_ = os.Chmod(path, 0600)
	_ = os.Remove(path)
}

func laneRestoreBusy(path string, err error) bool {
	return err != nil && strings.EqualFold(filepath.Base(path), "openbox-lane.exe") &&
		(errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_LOCK_VIOLATION))
}

// Go's Windows Chmod uses only owner-writable to set the read-only attribute.
func samePermissions(a, b os.FileMode) bool { return a&0200 == b&0200 }

func executableFile(path string, mode os.FileMode) bool {
	return mode&0111 != 0 || strings.EqualFold(filepath.Ext(path), ".exe")
}
