//go:build (darwin || linux) && !vaulte2e

package vaultlane

// e2eAppPaths is empty outside the vaulte2e build: only the OpenBox app is the app.
var e2eAppPaths = map[string]bool{}

func e2eSameBinary(int) bool { return false }

// E2E reports that this is the test build.
const E2E = false
