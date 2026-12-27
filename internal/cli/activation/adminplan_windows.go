//go:build windows

package activation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// On Windows a plan's owner is a security identifier, not a uid: the plan
// records the SID of the user who wrote it, and the elevated side checks the
// file and its folder are owned by that SID and sit in that user's own admin
// folder, found from the registry's profile list. UAC may elevate as a
// different administrator, so neither the environment nor the elevated
// token's own profile says whose plan it is.

// ownerFn has no Windows meaning: ownership is by SID (fileOwnerSID).
var ownerFn = func(os.FileInfo) (uid int, nlink uint64, ok bool) { return 0, 0, false }

// openNoFollow opens path read-only. A reparse point (a link or junction) is
// refused by the callers before they open.
func openNoFollow(path string) (*os.File, error) {
	if isReparsePoint(path) {
		return nil, fmt.Errorf("activation: %s is a link; refusing to follow it", path)
	}
	return os.Open(path)
}

// currentSID is this process's user SID.
func currentSID() (string, error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return tu.User.Sid.String(), nil
}

// lookupHomeFn resolves a SID's profile folder from the registry's profile
// list; a seam for tests.
var lookupHomeFn = func(sid string) (string, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList\`+sid, registry.QUERY_VALUE)
	if err != nil {
		return "", fmt.Errorf("no profile for %s: %w", sid, err)
	}
	defer k.Close()
	raw, _, err := k.GetStringValue("ProfileImagePath")
	if err != nil {
		return "", err
	}
	return registry.ExpandString(raw)
}

// LoadAdminPlan reads a plan for the elevated side without trusting the path
// it was given: the file must be a regular, single-link file that is no link,
// and it and its folder must be owned by the SID recorded inside and sit in
// that SID's own admin folder.
func LoadAdminPlan(path string) (AdminPlan, error) { return loadAdminPlan(path, lookupHomeFn) }

// LoadOwnAdminPlan is LoadAdminPlan for the developer's own run: the plan must
// belong to this user and sit in home's admin folder.
func LoadOwnAdminPlan(path, home string) (AdminPlan, error) {
	own, err := currentSID()
	if err != nil {
		return AdminPlan{}, err
	}
	return loadAdminPlan(path, func(sid string) (string, error) {
		if !strings.EqualFold(sid, own) {
			return "", fmt.Errorf("the plan belongs to %s, not this user", sid)
		}
		return home, nil
	})
}

func loadAdminPlan(path string, resolveHome func(string) (string, error)) (AdminPlan, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return AdminPlan{}, fmt.Errorf("activation: the admin plan path %q is not absolute and clean", path)
	}
	dir := filepath.Dir(path)
	if isReparsePoint(dir) {
		return AdminPlan{}, fmt.Errorf("activation: %s is a link", dir)
	}
	f, err := openNoFollow(path)
	if err != nil {
		return AdminPlan{}, err
	}
	defer f.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return AdminPlan{}, fmt.Errorf("activation: %w", err)
	}
	switch {
	case info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0:
		return AdminPlan{}, fmt.Errorf("activation: %s is not a regular file", path)
	case info.NumberOfLinks != 1:
		return AdminPlan{}, fmt.Errorf("activation: %s has %d links; refusing a hard-linked file", path, info.NumberOfLinks)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxAdminPlan+1))
	if err != nil {
		return AdminPlan{}, fmt.Errorf("activation: reading %s: %w", path, err)
	}
	if len(raw) > maxAdminPlan {
		return AdminPlan{}, fmt.Errorf("activation: %s is larger than %d bytes", path, maxAdminPlan)
	}
	var p AdminPlan
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return AdminPlan{}, fmt.Errorf("activation: %s is not an admin plan: %w", path, err)
	}
	if p.SID == "" {
		return AdminPlan{}, errors.New("activation: the plan names no owner SID")
	}
	for _, it := range []string{path, dir} {
		owner, err := fileOwnerSID(it)
		if err != nil {
			return AdminPlan{}, fmt.Errorf("activation: reading the owner of %s: %w", it, err)
		}
		if !strings.EqualFold(owner, p.SID) {
			return AdminPlan{}, fmt.Errorf("activation: %s is owned by %s but the plan names %s", it, owner, p.SID)
		}
	}
	home, err := resolveHome(p.SID)
	if err != nil {
		return AdminPlan{}, fmt.Errorf("activation: resolving the profile of %s: %w", p.SID, err)
	}
	if !strings.EqualFold(dir, AdminDir(filepath.Clean(home))) {
		return AdminPlan{}, fmt.Errorf("activation: %s is not in %s's admin folder %s", path, p.SID, AdminDir(home))
	}
	if err := p.validate(); err != nil {
		return AdminPlan{}, err
	}
	p.Path, p.Home, p.SHA256 = path, filepath.Clean(home), planDigest(raw)
	return p, nil
}

// claimOwner makes sid the owner of path. From an elevated prompt Windows
// gives new files and folders to the Administrators group rather than the
// user, and the loader requires the plan and its folder to be owned by the
// SID the plan names. A token may always name its own user as owner, so the
// writer can set this back; a non-elevated writer already owns them.
func claimOwner(path, sid string) error {
	if isReparsePoint(path) {
		return fmt.Errorf("activation: %s is a link", path)
	}
	owner, err := fileOwnerSID(path)
	if err != nil {
		return fmt.Errorf("activation: reading the owner of %s: %w", path, err)
	}
	if strings.EqualFold(owner, sid) {
		return nil
	}
	want, err := windows.StringToSid(sid)
	if err != nil {
		return fmt.Errorf("activation: %w", err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, want, nil, nil, nil); err != nil {
		return fmt.Errorf("activation: making %s the owner of %s: %w", sid, path, err)
	}
	return nil
}

func fileOwnerSID(path string) (string, error) {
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

func isReparsePoint(path string) bool {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return true
	}
	attrs, err := windows.GetFileAttributes(p16)
	return err == nil && attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}
