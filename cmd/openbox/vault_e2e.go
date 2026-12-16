//go:build (darwin || linux) && vaulte2e

package main

import (
	"context"
	"errors"
	"os"
)

// The vaulte2e build runs the vault helper named by OPENBOX_VAULT_E2E_HELPER (a debug build of
// openbox-vault, which may use a test Keychain service) without a signature pin. Never a
// release: see internal/resources/vaultlane/e2e_on.go.
func init() {
	vaultHelperPath = func() (string, error) {
		if p := os.Getenv("OPENBOX_VAULT_E2E_HELPER"); p != "" {
			return p, nil
		}
		return "", errors.New("vaulte2e build: set OPENBOX_VAULT_E2E_HELPER")
	}
	verifyVaultHelper = func(context.Context, string) error { return nil }
}
