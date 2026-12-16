//go:build !windows

// Package durablefs supplies file moves for workflows that sync file data
// before publishing and keep a recovery journal for related moves.
package durablefs

import "os"

func Rename(from, to string) error { return os.Rename(from, to) }

// PublishNew moves a staged file without overwriting an existing destination.
func PublishNew(from, to string) error {
	if err := os.Link(from, to); err != nil {
		return err
	}
	return os.Remove(from)
}

func SyncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
