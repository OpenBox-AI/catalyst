//go:build !windows

package setuptransaction

import (
	"os"
	"path/filepath"
)

// The file was flushed and closed before replacement. Preserve the directory
// flush as well: recovery must not acknowledge a journal entry still in cache.
func replaceDurable(source, target string) error {
	if err := os.Rename(source, target); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(target))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func removeTemporary(path string) { _ = os.Remove(path) }

func laneRestoreBusy(_ string, _ error) bool { return false }

func samePermissions(a, b os.FileMode) bool { return a.Perm() == b.Perm() }

func executableFile(_ string, mode os.FileMode) bool { return mode&0111 != 0 }
