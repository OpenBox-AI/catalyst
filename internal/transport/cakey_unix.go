//go:build !windows

package transport

import (
	"fmt"
	"os"
)

func requireOwnerOnly(keyPath string) error {
	info, err := os.Stat(keyPath)
	if err != nil {
		return fmt.Errorf("transport: stat CA key: %w", err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%w: %s is %04o; anything that can read it can impersonate the "+
			"provider to this machine. Run: chmod 600 %s", ErrCAPermissions, keyPath, perm, keyPath)
	}
	return nil
}

func writeKeyFile(keyPath string, data []byte) error { return os.WriteFile(keyPath, data, 0o600) }
