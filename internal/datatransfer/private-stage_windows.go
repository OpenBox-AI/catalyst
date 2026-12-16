package datatransfer

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/openbox-ai/openbox-shift-left/internal/durablefs"
	"golang.org/x/sys/windows"
)

// Use the same inheritable, protected owner-only DACL as native Desktop.
// Supply it at creation so the directory never inherits a broader ACL.
const privateDirectorySDDL = "D:P(A;OICI;FA;;;OW)"

func MkdirPrivate(path string) error {
	name, err := durablefs.PathPointer(path)
	if err != nil {
		return err
	}
	descriptor, err := windows.SecurityDescriptorFromString(privateDirectorySDDL)
	if err != nil {
		return err
	}
	attrs := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: descriptor,
	}
	if err := windows.CreateDirectory(name, &attrs); err != nil {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

func TempPrivateDir(parent, prefix string) (string, error) {
	if parent == "" {
		parent = os.TempDir()
	}
	for range 10 {
		path := filepath.Join(parent, prefix+rand.Text())
		if err := MkdirPrivate(path); err == nil {
			return path, nil
		} else if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", errors.New("could not allocate private backup staging directory")
}

func CheckPrivateDir(path string) error {
	name, err := durablefs.PathPointer(path)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("backup stage is not a regular directory")
	}
	sd, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !currentWindowsOwner(owner) {
		return errors.New("backup stage has a different owner")
	}
	control, _, err := sd.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return errors.New("backup stage inherits external permissions")
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil || dacl.AceCount != 1 {
		return errors.New("backup stage has other permissions")
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(dacl, 0, &ace); err != nil {
		return err
	}
	ownerRights, err := windows.StringToSid("S-1-3-4")
	if err != nil {
		return err
	}
	if ace == nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE ||
		ace.Header.AceFlags != windows.CONTAINER_INHERIT_ACE|windows.OBJECT_INHERIT_ACE ||
		!(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(ownerRights) {
		return errors.New("backup stage is not owner-only")
	}
	return nil
}

// A newly created Windows object uses the token's default owner. Elevated
// tokens can default to the local Administrators group instead of the user.
func currentWindowsOwner(owner *windows.SID) bool {
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err == nil && owner.Equals(user.User.Sid) {
		return true
	}
	var required uint32
	if err := windows.GetTokenInformation(token, windows.TokenOwner, nil, 0, &required); !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) || required == 0 {
		return false
	}
	data := make([]byte, required)
	if err := windows.GetTokenInformation(token, windows.TokenOwner, &data[0], required, &required); err != nil {
		return false
	}
	defaultOwner := *(**windows.SID)(unsafe.Pointer(&data[0]))
	return defaultOwner != nil && owner.Equals(defaultOwner)
}
