package storage

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// Create a protected, inheritable DACL at creation. On an existing directory
// check the DACL on the same handle, without changing its permissions.
func privateDir(dir string) error {
	sid := ownUID()
	if sid == "" {
		return errChanged
	}
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;OICI;FA;;;" + sid + ")")
	if err != nil {
		return err
	}
	h, err := openWindowsObject(dir, 0, shareAll, sd)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	id, err := handleIdent(h)
	if err != nil {
		return err
	}
	if id.Uid != sid || id.Kind != "dir" {
		return errChanged
	}
	got, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	control, _, err := got.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return errChanged
	}
	dacl, _, err := got.DACL()
	if err != nil || dacl == nil || dacl.AceCount != 1 {
		return errChanged
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(dacl, 0, &ace); err != nil {
		return err
	}
	if ace == nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != windows.CONTAINER_INHERIT_ACE|windows.OBJECT_INHERIT_ACE || (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String() != sid {
		return errChanged
	}
	return nil
}
