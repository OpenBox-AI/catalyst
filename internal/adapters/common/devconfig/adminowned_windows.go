//go:build windows

package devconfig

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// adminSIDs are the owners an administrator-controlled file or folder may
// have: SYSTEM, BUILTIN\Administrators and TrustedInstaller.
var adminSIDs = map[string]bool{
	"S-1-5-18":     true,
	"S-1-5-32-544": true,
	"S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464": true,
}

func defaultAdminOwner(owner string) bool { return adminSIDs[owner] }

func ownerSIDOf(path string) (string, error) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return "", err
	}
	return owner.String(), nil
}

func isReparse(path string) bool {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return true
	}
	attrs, err := windows.GetFileAttributes(p16)
	return err != nil || attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func notAdmin(path, owner string) error {
	return fmt.Errorf("%s is owned by %s, not an administrator, so it is no administrator-owned location", path, owner)
}

func checkAdminOwner(path string) error {
	if isReparse(path) {
		return fmt.Errorf("%s is a link", path)
	}
	owner, err := ownerSIDOf(path)
	if err != nil {
		return err
	}
	if !adminOwnerFn(owner) {
		return notAdmin(path, owner)
	}
	return nil
}

// CheckAdminFile requires path to be a regular file, no link, owned by an
// administrator. A missing file is the os error.
func CheckAdminFile(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return checkAdminOwner(path)
}

// CheckAdminDir requires dir to be a folder, no link, owned by an
// administrator: a standard user can create a folder under ProgramData, and
// one they made would let them put the file there. A folder that does not
// exist is the os error.
func CheckAdminDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	return checkAdminOwner(dir)
}

// CheckAdminDirChain requires dir and every folder above it, to the volume
// root, to pass CheckAdminDir.
func CheckAdminDirChain(dir string) error {
	if err := CheckAdminDir(dir); err != nil {
		return err
	}
	if parent := filepath.Dir(dir); parent != dir {
		return CheckAdminDirChain(parent)
	}
	return nil
}
