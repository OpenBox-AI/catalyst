//go:build !windows

package activation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

// ownerFn reports a file's owner uid and link count. A seam so a test can
// present a file owned by someone else without being root.
var ownerFn = func(fi os.FileInfo) (uid int, nlink uint64, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), uint64(st.Nlink), true
}

// openNoFollow opens path read-only, refusing a symlink as its last element.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

// claimOwner has nothing to do on Unix: the writer's own uid already owns
// what it creates.
func claimOwner(string, string) error { return nil }

// currentSID is Windows' owner identity; a Unix plan is owned by its uid.
func currentSID() (string, error) { return "", nil }

// lookupHomeFn resolves a uid's home directory from the user database. A
// seam so a test can point it at a temporary home.
var lookupHomeFn = func(uid int) (string, error) {
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}

// LoadAdminPlan reads a plan without trusting the path it was given. The
// directory must be a real 0700 directory and the file a single-link 0600
// regular file, both owned by the uid recorded inside, and the file must sit
// in that uid's own admin directory, resolved from the user database. The
// file is opened without following a symlink and read only from that open
// descriptor.
func LoadAdminPlan(path string) (AdminPlan, error) {
	return loadAdminPlan(path, lookupHomeFn)
}

// LoadOwnAdminPlan is LoadAdminPlan for the developer's own run: the plan must
// belong to the current uid and sit in home's admin directory, home being the
// one this process resolves for itself.
func LoadOwnAdminPlan(path, home string) (AdminPlan, error) {
	return loadAdminPlan(path, func(uid int) (string, error) {
		if uid != os.Getuid() {
			return "", fmt.Errorf("the plan belongs to uid %d, not this user", uid)
		}
		return home, nil
	})
}

func loadAdminPlan(path string, resolveHome func(int) (string, error)) (AdminPlan, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return AdminPlan{}, fmt.Errorf("activation: the admin plan path %q is not absolute and clean", path)
	}
	dir := filepath.Dir(path)
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return AdminPlan{}, fmt.Errorf("activation: %w", err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() || dirInfo.Mode().Perm() != 0o700 {
		return AdminPlan{}, fmt.Errorf("activation: %s must be a real directory with mode 0700", dir)
	}
	dirUID, _, ok := ownerFn(dirInfo)
	if !ok {
		return AdminPlan{}, fmt.Errorf("activation: cannot read the owner of %s on this OS", dir)
	}
	raw, fileUID, err := readOwnedFile(path, -1, true)
	if err != nil {
		return AdminPlan{}, err
	}
	var p AdminPlan
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return AdminPlan{}, fmt.Errorf("activation: %s is not an admin plan: %w", path, err)
	}
	if p.UID != fileUID || p.UID != dirUID {
		return AdminPlan{}, fmt.Errorf("activation: %s is owned by uid %d (directory %d) but names uid %d", path, fileUID, dirUID, p.UID)
	}
	home, err := resolveHome(p.UID)
	if err != nil {
		return AdminPlan{}, fmt.Errorf("activation: resolving the home of uid %d: %w", p.UID, err)
	}
	if dir != AdminDir(filepath.Clean(home)) {
		return AdminPlan{}, fmt.Errorf("activation: %s is not in uid %d's admin directory %s", path, p.UID, AdminDir(home))
	}
	if err := p.validate(); err != nil {
		return AdminPlan{}, err
	}
	p.Path, p.Home, p.SHA256 = path, filepath.Clean(home), planDigest(raw)
	return p, nil
}
