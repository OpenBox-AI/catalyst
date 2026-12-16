//go:build !windows

package store

import (
	"fmt"
	"os"
)

func createInboxFile(inbox string) (*os.File, error) {
	return os.CreateTemp(inbox, "proxy-*")
}

// ensureDir creates dir with mode 0700, or tightens an existing one.
func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("store: create %s: %w", dir, err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("store: stat %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("store: %s is not a directory", dir)
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("store: chmod %s: %w", dir, err)
		}
	}
	return nil
}
