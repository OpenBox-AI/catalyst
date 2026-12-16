package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/datatransfer"
	"github.com/openbox-ai/openbox-shift-left/internal/durablefs"
)

const transferTransactionDir = "transfer-recovery"

var transferReplacementNames = []string{
	"store", "finops", "preserved-evidence", "rules.yaml", "retention.json",
	"desktop-transfer.json", "transfer-setup.json", "rules.lock.yaml", "inference.json", transferRepositoryEntry,
}

type transferSwap struct {
	Name   string
	Target string
	Before bool
	After  bool
}

type transferJournal struct {
	Version   int
	Committed bool
	Swaps     []transferSwap
}

func transferWriteJournal(dir string, journal transferJournal) error {
	data, err := json.Marshal(journal)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(filepath.Join(dir, "journal.json"), data, 0o600); err != nil {
		return err
	}
	return durablefs.SyncDir(dir)
}

func transferExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return false, fmt.Errorf("unsupported transfer path")
	}
	return true, nil
}

// applyTransferFiles stages incoming files beside their final names. The
// journal and previous files remain available until verification and commit.
func applyTransferFiles(ctx context.Context, home, stage string, names []string, verify func() error) error {
	return applyTransferTargets(ctx, home, stage, names, "", verify)
}

func transferTarget(home, desktop, name string) (string, bool) {
	if slices.Contains(transferReplacementNames, name) {
		return filepath.Join(home, name), true
	}
	if desktop != "" && slices.Contains([]string{"setup-complete.json", "notify-settings.json"}, name) {
		return filepath.Join(desktop, name), true
	}
	return transferJournalTarget(home, name)
}

func applyTransferTargets(ctx context.Context, home, stage string, names []string, desktop string, verify func() error) error {
	dir := filepath.Join(home, transferTransactionDir)
	if err := datatransfer.MkdirPrivate(dir); err != nil {
		return err
	}
	old, next := filepath.Join(dir, "previous"), filepath.Join(dir, "incoming")
	journal := transferJournal{Version: 1}
	for _, path := range []string{old, next} {
		if err := os.Mkdir(path, 0o700); err != nil {
			return err
		}
	}
	for _, name := range names {
		target, ok := transferTarget(home, desktop, name)
		if !ok {
			return errors.New("invalid transfer replacement")
		}
		before, err := transferExists(target)
		if err != nil {
			return err
		}
		after, err := transferExists(filepath.Join(stage, name))
		if err != nil {
			return err
		}
		if after {
			if err := transferCopyTree(ctx, filepath.Join(stage, name), filepath.Join(next, name)); err != nil {
				return err
			}
		}
		journal.Swaps = append(journal.Swaps, transferSwap{Name: name, Target: filepath.Join(canonicalDir(filepath.Dir(target)), filepath.Base(target)), Before: before, After: after})
	}
	if err := transferSyncDirs(home, dir, next, old); err != nil {
		return err
	}
	if err := transferWriteJournal(dir, journal); err != nil {
		return err
	}
	for _, swap := range journal.Swaps {
		if err := ctx.Err(); err != nil {
			return err
		}
		path, _ := transferTarget(home, desktop, swap.Name)
		if swap.Before {
			if err := durablefs.Rename(path, transferSavedPath(old, swap.Name)); err != nil {
				return err
			}
			if err := transferSyncDirs(filepath.Dir(path), old); err != nil {
				return err
			}
		}
		if swap.After {
			if err := durablefs.Rename(filepath.Join(next, swap.Name), path); err != nil {
				return err
			}
			if err := transferSyncDirs(filepath.Dir(path), next); err != nil {
				return err
			}
		}
	}
	if err := verify(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	journal.Committed = true
	if err := transferWriteJournal(dir, journal); err != nil {
		return err
	}
	return recoverDesktopTransfer(home, desktop)
}

func recoverTransferFiles(home string) error {
	return recoverDesktopTransfer(home, "")
}

func recoverDesktopTransfer(home, desktop string) error {
	dir := filepath.Join(home, transferTransactionDir)
	err := datatransfer.CheckPrivateDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("invalid transfer recovery directory")
	}
	data, err := os.ReadFile(filepath.Join(dir, "journal.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		var journal transferJournal
		if json.Unmarshal(data, &journal) != nil || journal.Version != 1 {
			return errors.New("invalid transfer recovery journal")
		}
		if err := recoverTransferSwaps(home, desktop, dir, journal); err != nil {
			return err
		}
	}
	// Remove the journal last. A crash during cleanup must not turn a
	// committed transaction into an interrupted replacement.
	for _, name := range []string{"incoming", "previous"} {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return durablefs.SyncDir(home)
}

func recoverTransferSwaps(home, desktop, dir string, journal transferJournal) error {
	old, next := filepath.Join(dir, "previous"), filepath.Join(dir, "incoming")
	seen := map[string]bool{}
	for _, swap := range journal.Swaps {
		target, valid := transferTarget(home, desktop, swap.Name)
		if seen[swap.Name] || !valid {
			return errors.New("invalid transfer recovery target")
		}
		bound := filepath.Join(canonicalDir(filepath.Dir(target)), filepath.Base(target))
		if bound != swap.Target {
			return errors.New("invalid transfer recovery target")
		}
		seen[swap.Name] = true
	}
	if journal.Committed {
		return nil
	}
	for _, swap := range slices.Backward(journal.Swaps) {
		path, _ := transferTarget(home, desktop, swap.Name)
		saved := transferSavedPath(old, swap.Name)
		hadBefore, err := transferExists(saved)
		if err != nil {
			return err
		}
		if hadBefore {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
			if err := durablefs.Rename(saved, path); err != nil {
				return err
			}
			if err := transferSyncDirs(filepath.Dir(path), old); err != nil {
				return err
			}
		} else if !swap.Before && swap.After {
			incoming, err := transferExists(filepath.Join(next, swap.Name))
			if err != nil {
				return err
			}
			if !incoming {
				if err := os.RemoveAll(path); err != nil {
					return err
				}
				if err := durablefs.SyncDir(filepath.Dir(path)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func transferSavedPath(root, name string) string {
	return filepath.Join(root, fmt.Sprintf("%x", sha256.Sum256([]byte(name))))
}

func transferSyncDirs(paths ...string) error {
	for _, path := range paths {
		if err := durablefs.SyncDir(path); err != nil {
			return err
		}
	}
	return nil
}

func transferCopyTree(ctx context.Context, from, to string) error {
	return filepath.WalkDir(from, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		dest := filepath.Join(to, rel)
		if entry.IsDir() {
			if err := os.Mkdir(dest, 0o700); err != nil {
				return err
			}
			return durablefs.SyncDir(filepath.Dir(dest))
		}
		if !entry.Type().IsRegular() {
			return errors.New("transfer source is not a regular file")
		}
		return transferCopyFile(path, dest)
	})
}

func transferCopyFile(source, dest string) error {
	before, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !before.Mode().IsRegular() {
		return errors.New("transfer source is not a regular file")
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	opened, err := in.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return errors.New("transfer source changed")
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	size, copyErr := io.CopyN(out, in, before.Size())
	err = errors.Join(copyErr, out.Sync(), out.Close())
	if err != nil {
		return err
	}
	after, err := os.Lstat(source)
	if err != nil || !os.SameFile(before, after) || after.Size() != size || !after.ModTime().Equal(before.ModTime()) {
		return errors.New("transfer source changed")
	}
	return durablefs.SyncDir(filepath.Dir(dest))
}
