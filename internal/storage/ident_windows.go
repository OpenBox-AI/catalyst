package storage

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const Supported = true

var (
	errOtherVolume = errors.New("on another volume")
	errChanged     = errors.New("no longer the file the session created")
)

type ident struct {
	Links      uint64
	Dev, Ino   uint64
	Generation string
	Uid        string
	Kind       string
	Birth      time.Time
}

func ownUID() string {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user.User.Sid == nil {
		return ""
	}
	return user.User.Sid.String()
}

func sameObject(a, b ident) bool {
	return a.Uid != "" && a.Uid == b.Uid && a.Dev == b.Dev && a.Ino == b.Ino && a.Kind == b.Kind && a.Generation != "" && a.Generation == b.Generation
}

func fileError(err error) error {
	var status windows.NTStatus
	if errors.As(err, &status) {
		err = status.Errno()
	}
	switch err {
	case windows.ERROR_SHARING_VIOLATION, windows.ERROR_LOCK_VIOLATION:
		return syscall.EBUSY
	case windows.ERROR_NOT_SAME_DEVICE:
		return errOtherVolume
	default:
		return err
	}
}

const shareAll = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE

// Allow only absolute local disk paths. OBJ_DONT_REPARSE covers intermediate
// components and FILE_OPEN_REPARSE_POINT lets us reject the final component.
func openDiskObject(path string, access, share uint32) (windows.Handle, error) {
	return openWindowsObject(path, access, share, nil)
}

func openWindowsObject(path string, access, share uint32, private *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	path = filepath.Clean(path)
	volume := filepath.VolumeName(path)
	if !filepath.IsAbs(path) || len(volume) != 2 || volume[1] != ':' || strings.Contains(path[2:], ":") {
		return 0, errChanged
	}
	drive, err := windows.UTF16PtrFromString(volume + "\\")
	if err != nil || windows.GetDriveType(drive) != windows.DRIVE_FIXED {
		return 0, errChanged
	}
	name, err := windows.NewNTUnicodeString("\\??\\" + path)
	if err != nil {
		return 0, err
	}
	oa := windows.OBJECT_ATTRIBUTES{ObjectName: name, Attributes: windows.OBJ_DONT_REPARSE | windows.OBJ_CASE_INSENSITIVE}
	oa.Length = uint32(unsafe.Sizeof(oa))
	disposition, options := uint32(windows.FILE_OPEN), uint32(windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT)
	if private != nil {
		oa.SecurityDescriptor = private
		disposition = windows.FILE_OPEN_IF
		options |= windows.FILE_DIRECTORY_FILE
	}
	var h windows.Handle
	var io windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&h, access|windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, &oa, &io, nil, 0, share, disposition, options, 0, 0)
	if err != nil {
		return 0, fileError(err)
	}
	return h, nil
}

func lstatIdent(path string) (ident, error) {
	h, err := openDiskObject(path, 0, shareAll)
	if err != nil {
		return ident{}, err
	}
	defer windows.CloseHandle(h)
	return handleIdent(h)
}

func handleIdent(h windows.Handle) (ident, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return ident{}, fileError(err)
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != 0 || info.NumberOfLinks == 0 {
		return ident{}, errChanged
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return ident{}, fileError(err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.IsValid() || owner.String() == "" {
		return ident{}, errChanged
	}
	// FILE_ID_INFO retains the entire 128-bit ID, including on ReFS.
	var fileID struct {
		Volume uint64
		ID     [16]byte
	}
	if err := windows.GetFileInformationByHandleEx(h, windows.FileIdInfo, (*byte)(unsafe.Pointer(&fileID)), uint32(unsafe.Sizeof(fileID))); err != nil {
		return ident{}, fileError(err)
	}
	if fileID.ID == [16]byte{} || fileID.Volume == 0 || info.CreationTime == (windows.Filetime{}) {
		return ident{}, errChanged
	}
	kind := "file"
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		kind = "dir"
	}
	return ident{Uid: owner.String(), Dev: fileID.Volume, Ino: binary.LittleEndian.Uint64(fileID.ID[:8]), Generation: fmt.Sprintf("%x:%08x%08x", fileID.ID, info.CreationTime.HighDateTime, info.CreationTime.LowDateTime), Kind: kind, Links: uint64(info.NumberOfLinks), Birth: time.Unix(0, info.CreationTime.Nanoseconds())}, nil
}

func scratchAccount() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(ownUID())))
}

func diskFree(path string) *int {
	p, err := windows.UTF16PtrFromString(path)
	var available, total uint64
	if err != nil || windows.GetDiskFreeSpaceEx(p, &available, &total, nil) != nil || total == 0 {
		return nil
	}
	percent := int(float64(available) * 100 / float64(total))
	return &percent
}
