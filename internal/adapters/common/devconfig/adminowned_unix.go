//go:build !windows

package devconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

func defaultAdminOwner(owner string) bool { return owner == "0" }

func uidOf(path string, fi os.FileInfo) (string, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("cannot read the owner of %s", path)
	}
	return strconv.FormatUint(uint64(st.Uid), 10), nil
}

func notRoot(path, uid string) error {
	return fmt.Errorf("%s is owned by uid %s, not root, so it is no administrator-owned location; have IT fix its ownership", path, uid)
}

func writableByOthers(path string) error {
	return fmt.Errorf("%s is writable by users other than root, so it is no administrator-owned location", path)
}

// CheckAdminFile requires path to be a regular file, no link, owned by an
// administrator and writable by nobody else. A missing file is the os error.
func CheckAdminFile(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	return CheckAdminFileInfo(path, fi)
}

// CheckAdminFileInfo is CheckAdminFile on a file already described: fi is the
// Lstat of path, or the Stat of the open file (a check that must hold for the
// very file about to be read or copied, not for what the name leads to later).
func CheckAdminFileInfo(path string, fi os.FileInfo) error {
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("%s is a link", path)
	case !fi.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", path)
	}
	owner, err := uidOf(path, fi)
	if err != nil {
		return err
	}
	if !adminOwnerFn(owner) {
		return notRoot(path, owner)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return writableByOthers(path)
	}
	return nil
}

// CheckAdminDirChain requires dir and every folder above it to be one only
// an administrator can change. A folder link an administrator owns (macOS's
// /etc -> private/etc) is followed, and its target checked the same way. A
// sticky folder an administrator owns (/tmp) passes: nobody else can rename
// or remove what is in it. A folder that does not exist is the os error.
func CheckAdminDirChain(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	owner, err := uidOf(dir, fi)
	if err != nil {
		return err
	}
	if !adminOwnerFn(owner) {
		return notRoot(dir, owner)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		target, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return err
		}
		if err := CheckAdminDirChain(target); err != nil {
			return err
		}
	} else {
		if !fi.IsDir() {
			return fmt.Errorf("%s is not a folder", dir)
		}
		if fi.Mode().Perm()&0o022 != 0 && fi.Mode()&os.ModeSticky == 0 {
			return writableByOthers(dir)
		}
	}
	if parent := filepath.Dir(dir); parent != dir {
		return CheckAdminDirChain(parent)
	}
	return nil
}
