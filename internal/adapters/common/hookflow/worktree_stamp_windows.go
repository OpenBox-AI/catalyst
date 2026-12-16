//go:build windows

package hookflow

import (
	"os"
	"unsafe"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"golang.org/x/sys/windows"
)

func worktreeFileID(root *os.Root, path string, info os.FileInfo) (string, int64) {
	f, opened, err := devconfig.OpenRegularInRoot(root, path)
	if err != nil {
		return "", 0
	}
	defer f.Close()
	if !os.SameFile(opened, info) {
		return "", 0
	}
	id, err := sourceFileIdentity(f, opened)
	if err != nil {
		return "", 0
	}
	// FILE_BASIC_INFO includes the filesystem's change time, independently
	// of the last-write timestamp supplied by the application.
	var basic struct {
		Created, Accessed, Written, Changed int64
		Attributes, Padding                 uint32
	}
	if windows.GetFileInformationByHandleEx(windows.Handle(f.Fd()), windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))) != nil || basic.Changed == 0 {
		return "", 0
	}
	changed := windows.Filetime{LowDateTime: uint32(basic.Changed), HighDateTime: uint32(basic.Changed >> 32)}
	return id, changed.Nanoseconds()
}
