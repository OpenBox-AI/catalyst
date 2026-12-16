package devconfig

import "path/filepath"

// An administrator-owned file is one only an administrator can change: a
// regular file, no link, whose owner is root (on Windows SYSTEM,
// Administrators or TrustedInstaller) and, on Unix, which no other user can
// write, in a folder chain of which the same holds. A file the developer, or
// the agent running as the developer, could have written is no
// administrator's mandate, wherever it sits.
//
// This file and its per-system siblings are the only implementation of those
// rules: the CLI's elevated install steps (cmd/openbox) call CheckAdminFile,
// CheckAdminFileInfo and CheckAdminDirChain (CheckAdminDir on Windows) and
// keep only what is theirs on top, such as creating a folder or reading the
// file.

// adminOwnerFn reports whether owner (a uid on Unix, a SID on Windows) is an
// administrator's. A seam: a test, which cannot be root, stands in.
var adminOwnerFn = defaultAdminOwner

// SetAdminOwnerForTest makes fn decide which owner is an administrator's and
// returns the function that puts the system's rule back.
func SetAdminOwnerForTest(fn func(owner string) bool) (restore func()) {
	prev := adminOwnerFn
	adminOwnerFn = fn
	return func() { adminOwnerFn = prev }
}

// CheckAdminOwned requires path to be an administrator-owned regular file in
// an administrator-owned folder chain. A missing file is the os error.
func CheckAdminOwned(path string) error {
	if err := CheckAdminDirChain(filepath.Dir(path)); err != nil {
		return err
	}
	return CheckAdminFile(path)
}

// AdminOwner reports whether owner (a uid on Unix, a SID on Windows) is an
// administrator's by the rule in force. It is the one rule every
// administrator-owned check, here and in the CLI's install steps, asks.
func AdminOwner(owner string) bool { return adminOwnerFn(owner) }
