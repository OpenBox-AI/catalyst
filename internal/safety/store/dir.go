// Package store owns the Safety check's local state directory: the per-device
// fingerprint key, the directory resolvers, the finding record, its append,
// read and drain, and the finding_id, dedupe_key and fingerprint formulas. No
// other package resolves the directory, defines a finding record or computes
// those ids; the hook, the scanner, the relay and `openbox scan` import this one.
//
// Everything here stays on the device. Findings carry rule ids and keyed
// fingerprints, never matched text.
package store

import (
	"os"
	"path/filepath"
	"time"
)

// StaleAfter is the age at which posture and doctor report the team bundle as stale.
const StaleAfter = 7 * 24 * time.Hour

// EnvDir is the variable a lane unit carries to point a daemon (which has no
// $HOME) at the safety directory. Hooks never read it: they derive the
// directory from devconfig.Home(), where a managed home pin wins.
const EnvDir = "OPENBOX_SAFETY_DIR"

// Dir is the safety directory under an OpenBox home (devconfig.Home()). It
// never reads the environment.
func Dir(home string) string {
	return filepath.Join(home, "safety")
}

// LaneDir is the safety directory for a lane daemon or the scanner CLI:
// $OPENBOX_SAFETY_DIR when set to an absolute path, else Dir(home).
func LaneDir(getenv func(string) string, home string) string {
	if p := getenv(EnvDir); p != "" && filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return Dir(home)
}

// SocketPath is the scanner socket in a safety directory.
func SocketPath(dir string) string { return filepath.Join(dir, "scanner.sock") }

// FindingsDir is where finding files live.
func FindingsDir(dir string) string { return filepath.Join(dir, "findings") }

// InboxDir is where a client leaves a large block for the scanner to read.
func InboxDir(dir string) string { return filepath.Join(dir, "scanner", "inbox") }

// CreateInboxFile opens a new, account-private file for a large scanner block.
// The sender closes it before passing its path to the scanner.
func CreateInboxFile(dir string) (*os.File, error) {
	inbox := InboxDir(dir)
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		return nil, err
	}
	return createInboxFile(inbox)
}

// EnsurePrivateDir prepares the safety directory with account-scoped access.
// Existing Windows ACLs are verified, never rewritten.
func EnsurePrivateDir(dir string) error { return ensureDir(dir) }
