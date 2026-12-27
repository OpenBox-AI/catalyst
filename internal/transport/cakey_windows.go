//go:build windows

package transport

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	sidSystem         = "S-1-5-18"
	sidAdministrators = "S-1-5-32-544"
)

// requireOwnerOnly reads who Windows lets open the key: this account, SYSTEM and
// Administrators, as a file in the account's own profile has. It never changes
// the access list; the developer decides what to do about a shared one.
func requireOwnerOnly(keyPath string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("transport: read this account's identity: %w", err)
	}
	sd, err := windows.GetNamedSecurityInfo(keyPath, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("transport: read who can open the CA key: %w", err)
	}
	if err := keyAccess(sd, user.User.Sid.String()); err != nil {
		return fmt.Errorf("%w: %s: %w; anything that can read it can impersonate the provider to "+
			`this machine. Run: icacls "%s" /inheritance:r /grant:r "*%s:F"`,
			ErrCAPermissions, keyPath, err, keyPath, user.User.Sid)
	}
	return nil
}

func keyAccess(sd *windows.SECURITY_DESCRIPTOR, user string) error {
	trusted := func(sid string) bool { return sid == user || sid == sidSystem || sid == sidAdministrators }
	// A key written from an elevated terminal is owned by Administrators.
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !trusted(owner.String()) {
		return errors.New("another account owns it")
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return errors.New("it has no access list, so every account can open it")
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			return err
		}
		switch {
		case ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE,
			ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0:
			continue
		case ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE:
			return errors.New("it has an access rule OpenBox cannot read")
		case !trusted((*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()):
			return errors.New("another account can open it")
		}
	}
	return nil
}

// writeKeyFile creates the key already private, so it is never readable through
// what its folder would pass on.
func writeKeyFile(keyPath string, data []byte) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sid := user.User.Sid.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;;FA;;;" + sid + ")(A;;FA;;;SY)")
	if err != nil {
		return err
	}
	path, err := windows.UTF16PtrFromString(keyPath)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(path, windows.GENERIC_WRITE, 0,
		&windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd},
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return &os.PathError{Op: "create", Path: keyPath, Err: err}
	}
	f := os.NewFile(uintptr(h), keyPath)
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}
