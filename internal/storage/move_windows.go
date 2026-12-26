package storage

import (
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func moveExact(from string, want *ident, dst, to string) error {
	if !filepath.IsLocal(to) || to == "." || filepath.Base(to) != to || strings.ContainsAny(to, "/\\:") || strings.TrimRight(to, " .") != to {
		return errChanged
	}
	access := uint32(windows.DELETE)
	if want == nil || want.Kind == "file" {
		access |= windows.FILE_WRITE_ATTRIBUTES
	}
	src, err := openDiskObject(from, access, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(src)
	current, err := handleIdent(src)
	if err != nil {
		return err
	}
	if current.Uid != ownUID() || current.Kind == "file" && current.Links != 1 || want != nil && !sameObject(current, *want) {
		return errChanged
	}
	parent, err := openDiskObject(dst, windows.FILE_TRAVERSE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(parent)
	dir, err := handleIdent(parent)
	if err != nil {
		return err
	}
	if dir.Kind != "dir" || dir.Uid != current.Uid {
		return errChanged
	}
	if dir.Dev != current.Dev {
		return errOtherVolume
	}
	var birth windows.Filetime
	if current.Kind == "file" {
		if err := windows.GetFileTime(src, &birth, nil, nil); err != nil {
			return fileError(err)
		}
	}
	if err := renameHandle(src, parent, to); err != nil {
		return err
	}
	// Windows can tunnel the creation time of a recently deleted target
	// onto the renamed file. Restore the exact FILETIME on the pinned
	// source before checking the destination against the saved generation.
	if current.Kind == "file" {
		var moved windows.Filetime
		if err := windows.GetFileTime(src, &moved, nil, nil); err != nil {
			return fileError(err)
		}
		if moved != birth {
			if err := windows.SetFileTime(src, &birth, nil, nil); err != nil {
				return fileError(err)
			}
		}
	}
	got, err := lstatIdent(filepath.Join(dst, to))
	if err != nil || !sameObject(got, current) {
		return errChanged
	}
	return nil
}

// FILE_RENAME_INFORMATION uses an un-terminated UTF-16 name relative to
// the pinned destination. ReplaceIfExists stays zero.
func renameHandle(source, parent windows.Handle, name string) error {
	units, err := windows.UTF16FromString(name)
	if err != nil {
		return err
	}
	units = units[:len(units)-1]
	var record struct {
		ReplaceIfExists uint32
		RootDirectory   windows.Handle
		FileNameLength  uint32
		FileName        [255]uint16
	}
	if len(units) == 0 || len(units) > len(record.FileName) {
		return errChanged
	}
	record.RootDirectory = parent
	record.FileNameLength = uint32(2 * len(units))
	copy(record.FileName[:], units)
	size := uint32(unsafe.Offsetof(record.FileName)) + record.FileNameLength
	var io windows.IO_STATUS_BLOCK
	return fileError(windows.NtSetInformationFile(source, &io, (*byte)(unsafe.Pointer(&record)), size, windows.FileRenameInformation))
}
