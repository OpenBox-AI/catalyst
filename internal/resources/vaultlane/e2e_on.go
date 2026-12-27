//go:build (darwin || linux) && vaulte2e

package vaultlane

import (
	"os"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
)

// The vaulte2e build is the documented test seam for checking the vault end to end on a real
// Mac without the OpenBox app: a caller running this very binary counts as the app for the
// app's paths. It is never part of a release (release builds take no build tags), and the
// binary says so when it starts the lane.
var e2eAppPaths = map[string]bool{"/vault/status": true, "/vault/offer": true, "/vault/answer": true, "/vault/accounts": true}

func e2eSameBinary(peer int) bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	if r, err := filepath.EvalSymlinks(self); err == nil {
		self = r
	}
	p := sysinfo.ExePath(peer)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return p != "" && p == self
}

// E2E reports that this is the test build.
const E2E = true
