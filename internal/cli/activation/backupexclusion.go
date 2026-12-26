package activation

import (
	"context"
	"errors"
	"fmt"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// BackupExclusion is one folder `init` keeps out of Time Machine, with what
// `tmutil isexcluded` said about it before OpenBox touched it. The prior
// state is recorded before the exclusion is written, so a run killed between
// the two still leaves the record uninstall restores from.
type BackupExclusion struct {
	Path          string `json:"path"`
	PriorExcluded bool   `json:"prior_excluded"`
	RecordedAt    string `json:"recorded_at,omitempty"`
}

// BackupRestore is what RestoreBackupFolder did with one folder.
type BackupRestore string

const (
	// BackupFolderGone: the folder no longer exists, so its exclusion (an
	// attribute on the folder) went with it.
	BackupFolderGone BackupRestore = "gone"
	// BackupLeftExcluded: the developer had excluded the folder before
	// `init`, so it stays excluded.
	BackupLeftExcluded BackupRestore = "left_excluded"
	// BackupExclusionRemoved: the exclusion `init` added is removed.
	BackupExclusionRemoved BackupRestore = "removed"
	// BackupAlreadyIncluded: `init` excluded it, but something else already
	// put it back in backups; nothing to undo.
	BackupAlreadyIncluded BackupRestore = "already_included"
)

// ErrBackupExclusionUnsupported is returned off macOS: OpenBox manages no
// backup exclusion there, and the docs tell the developer what to exclude.
var ErrBackupExclusionUnsupported = errors.New("activation: backup exclusion is managed on macOS only")

// BackupExclusionSupported reports whether this host has Time Machine's
// sticky exclusion, the one form that needs no administrator rights.
func BackupExclusionSupported() bool { return currentGOOS == "darwin" }

// BackupExcluded asks Time Machine whether path is excluded.
func BackupExcluded(ctx context.Context, run Runner, path string) (bool, error) {
	out, err := run(ctx, "tmutil", "isexcluded", path)
	if err != nil {
		return false, fmt.Errorf("activation: tmutil isexcluded %s: %w", path, err)
	}
	switch state := strings.TrimSpace(string(out)); {
	case strings.HasPrefix(state, "[Excluded]"):
		return true, nil
	case strings.HasPrefix(state, "[Included]"):
		return false, nil
	default:
		return false, fmt.Errorf("activation: tmutil isexcluded %s answered %.200q, which is neither excluded nor included", path, state)
	}
}

// CheckStorageBackupPath refuses redirected storage leaves and parents during
// setup, doctor and rollback. Missing components may still be created by init.
func CheckStorageBackupPath(path string) error {
	parent := filepath.Dir(path)
	if filepath.Base(parent) != "storage" || (filepath.Base(path) != "trash" && filepath.Base(path) != "cache") {
		return nil
	}
	for _, dir := range []string{filepath.Dir(parent), parent, path} {
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("refusing backup change through a link or non-directory %s", dir)
		}
	}
	return nil
}

// ExcludeFromBackups keeps path out of Time Machine with a sticky exclusion,
// recording the prior state first. A rerun keeps the first recorded prior
// state, because by then the live one is OpenBox's own, and re-adds the
// exclusion only if it is missing.
func ExcludeFromBackups(ctx context.Context, run Runner, homeDir, path string) (BackupExclusion, error) {
	if !BackupExclusionSupported() {
		return BackupExclusion{}, ErrBackupExclusionUnsupported
	}
	if !filepath.IsAbs(path) {
		return BackupExclusion{}, fmt.Errorf("activation: %q is not an absolute path", path)
	}
	path = filepath.Clean(path)
	if err := CheckStorageBackupPath(path); err != nil {
		return BackupExclusion{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return BackupExclusion{}, fmt.Errorf("activation: cannot exclude %s from backups: %w", path, err)
	}
	if !info.IsDir() {
		return BackupExclusion{}, fmt.Errorf("activation: cannot exclude %s from backups: not a folder", path)
	}

	record, err := loadRecord(homeDir)
	if err != nil {
		return BackupExclusion{}, err
	}
	live, err := BackupExcluded(ctx, run, path)
	if err != nil {
		return BackupExclusion{}, err
	}
	if err := setuptransaction.CaptureBackup(path, live); err != nil {
		return BackupExclusion{}, err
	}
	i := slices.IndexFunc(record.BackupExclusions, func(e BackupExclusion) bool { return e.Path == path })
	if i < 0 {
		record.BackupExclusions = append(record.BackupExclusions, BackupExclusion{
			Path:          path,
			PriorExcluded: live,
			RecordedAt:    time.Now().UTC().Format(time.RFC3339),
		})
		i = len(record.BackupExclusions) - 1
		if err := saveRecord(homeDir, record); err != nil {
			return BackupExclusion{}, err
		}
	}
	entry := record.BackupExclusions[i]
	if live {
		return entry, nil
	}
	if _, err := run(ctx, "tmutil", "addexclusion", path); err != nil {
		return entry, fmt.Errorf("activation: tmutil addexclusion %s: %w", path, err)
	}
	excluded, err := BackupExcluded(ctx, run, path)
	if err != nil {
		return entry, err
	}
	if !excluded {
		return entry, fmt.Errorf("activation: tmutil addexclusion %s reported success, but the folder is still included in backups", path)
	}
	return entry, nil
}

// LoadBackupExclusions is every folder `init` recorded and uninstall has not
// restored yet.
func LoadBackupExclusions(homeDir string) ([]BackupExclusion, error) {
	record, err := loadRecord(homeDir)
	if err != nil {
		return nil, err
	}
	return record.BackupExclusions, nil
}

// RestoreBackupFolder puts one recorded folder back the way `init` found it:
// an exclusion OpenBox added is removed, one the developer had is left, and a
// folder that no longer exists took its exclusion with it. It reads and writes
// no record, so a caller that holds the entries can restore them after the
// record file is gone; SaveBackupExclusions writes back what is still owed.
func RestoreBackupFolder(ctx context.Context, run Runner, entry BackupExclusion) (BackupRestore, error) {
	if err := CheckStorageBackupPath(entry.Path); err != nil {
		return "", err
	}
	switch _, statErr := os.Lstat(entry.Path); {
	case errors.Is(statErr, os.ErrNotExist):
		return BackupFolderGone, nil
	case statErr != nil:
		return "", fmt.Errorf("activation: cannot inspect %s: %w", entry.Path, statErr)
	case entry.PriorExcluded:
		return BackupLeftExcluded, nil
	}
	live, err := BackupExcluded(ctx, run, entry.Path)
	if err != nil {
		return "", err
	}
	if !live {
		return BackupAlreadyIncluded, nil
	}
	if _, err := run(ctx, "tmutil", "removeexclusion", entry.Path); err != nil {
		return "", fmt.Errorf("activation: tmutil removeexclusion %s: %w", entry.Path, err)
	}
	still, err := BackupExcluded(ctx, run, entry.Path)
	if err != nil {
		return "", err
	}
	if still {
		return "", fmt.Errorf("activation: tmutil removeexclusion %s reported success, but the folder is still excluded", entry.Path)
	}
	return BackupExclusionRemoved, nil
}

// SaveBackupExclusions replaces the record's backup exclusions with owed, the
// entries a later uninstall must still restore. It writes no file just to say
// nothing is owed.
func SaveBackupExclusions(homeDir string, owed []BackupExclusion) error {
	record, err := loadRecord(homeDir)
	if err != nil {
		return err
	}
	_, statErr := os.Lstat(RecordPath(homeDir))
	if len(owed) == 0 && errors.Is(statErr, os.ErrNotExist) {
		return nil
	}
	record.BackupExclusions = slices.Clone(owed)
	if len(owed) == 0 {
		record.BackupExclusions = nil
	}
	return saveRecord(homeDir, record)
}

// RemoveRecordIfEmpty deletes activation.json once nothing in it is owed a
// restore: no lane, no system activation, no backup exclusion. removed
// reports whether a file was deleted.
func RemoveRecordIfEmpty(homeDir string) (removed bool, err error) {
	path := RecordPath(homeDir)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	record, err := loadRecord(homeDir)
	if err != nil {
		return false, err
	}
	if len(record.Lanes) > 0 || record.System != nil || len(record.BackupExclusions) > 0 {
		return false, nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("activation: removing %s: %w", path, err)
	}
	return true, nil
}
