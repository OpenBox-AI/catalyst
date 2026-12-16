//go:build windows

package store

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows chmod only changes the read-only attribute. Create new directories
// with a private inheritable DACL; never rewrite an existing ACL, which a setup
// file snapshot cannot restore. Refuse unsafe existing directories instead.
func ensureDir(dir string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("store: account identity: %w", err)
	}
	fi, err := os.Lstat(dir)
	if err == nil {
		if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("store: %s is not a plain directory", dir)
		}
		return verifyPrivateDirectory(dir, user.User.Sid)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	sa, err := privateWindowsAttributes(user.User.Sid, "OICI")
	if err != nil {
		return err
	}
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(path, sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return fmt.Errorf("store: create private directory: %w", err)
	}
	return verifyPrivateDirectory(dir, user.User.Sid)
}

// The owner and LocalSystem get full access. Directories pass these rules to
// children with OICI; a file needs no inheritance flags.
func privateWindowsAttributes(owner *windows.SID, inheritFlags string) (*windows.SecurityAttributes, error) {
	sid := owner.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;" + inheritFlags + ";FA;;;" + sid + ")(A;" + inheritFlags + ";FA;;;SY)")
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

func createInboxFile(inbox string) (*os.File, error) {
	// An elevated token can default to a group owner. Set the user's SID
	// and private DACL at creation, before any block content is written.
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sa, err := privateWindowsAttributes(user.User.Sid, "")
	if err != nil {
		return nil, err
	}
	for range 10 {
		name := filepath.Join(inbox, "proxy-"+rand.Text())
		path, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return nil, err
		}
		handle, err := windows.CreateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if errors.Is(err, windows.ERROR_FILE_EXISTS) {
			continue
		}
		if err != nil {
			return nil, &os.PathError{Op: "create inbox file", Path: name, Err: err}
		}
		return os.NewFile(uintptr(handle), name), nil
	}
	return nil, errors.New("could not allocate a new scanner inbox file")
}

// ValidatePrivateDir checks an existing directory without changing its ACL.
// A missing directory is valid: EnsurePrivateDir creates it securely at setup.
func ValidatePrivateDir(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("store: %s is not a plain directory", path)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	return verifyPrivateDirectory(path, user.User.Sid)
}

func verifyPrivateDirectory(path string, user *windows.SID) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("store: read directory access: %w", err)
	}
	if err := privateDirectoryAccess(sd, user); err != nil {
		return fmt.Errorf("store: unsafe Windows safety directory %s: %w; choose an account-private OpenBox home", path, err)
	}
	return nil
}

func privateDirectoryAccess(sd *windows.SECURITY_DESCRIPTOR, user *windows.SID) error {
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	if owner == nil || !owner.Equals(user) {
		return errors.New("directory is not owned by the current account")
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return errors.New("directory has no restrictive DACL")
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			return err
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return errors.New("directory uses an unsupported access rule")
		}
		principal := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		id := principal.String()
		if principal.Equals(user) || id == "S-1-5-18" || id == "S-1-5-32-544" {
			continue
		}
		if id == "S-1-3-0" && ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		return errors.New("directory grants access to another account")
	}
	return nil
}
