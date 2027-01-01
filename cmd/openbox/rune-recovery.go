//go:build rune_desktop

package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

// The normal process entry initializes tracing and can create lock files.
// Only this private Rune command exits before that initialization.
func init() {
	if len(os.Args) < 2 || os.Args[1] != "rune-recovery" {
		return
	}
	var err error
	switch {
	case len(os.Args) == 3 && os.Args[2] == "--json":
		err = json.NewEncoder(os.Stdout).Encode(probeRuneRecovery())
	case len(os.Args) == 3 && os.Args[2] == "--watch":
		err = watchRuneRecovery(os.Stdin, os.Stdout)
	default:
		os.Exit(2)
	}
	if err != nil {
		os.Exit(exitError)
	}
	os.Exit(exitOK)
}

// watchRuneRecovery looks at the profile again for every byte it reads and
// ends with its input. The app keeps one open so that a look does not cost a
// program start. Nothing is held or remembered between two looks.
func watchRuneRecovery(in io.Reader, out io.Writer) error {
	ask := make([]byte, 1)
	for {
		if _, err := io.ReadFull(in, ask); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := json.NewEncoder(out).Encode(probeRuneRecovery()); err != nil {
			return err
		}
	}
}

type runeRecovery struct {
	SchemaVersion    int    `json:"schema_version"`
	Backup           string `json:"backup"`
	SetupPending     *bool  `json:"setup_pending"`
	UninstallPending *bool  `json:"uninstall_pending"`
}

func probeRuneRecovery() runeRecovery {
	unknown := runeRecovery{SchemaVersion: 1, Backup: "unknown"}
	home, err := devconfig.Home()
	if err != nil || !validDesktopTransferPath(home) || !runeDirectory(home) {
		return unknown
	}
	var locks runeReadLocks
	defer locks.close()
	for _, path := range []string{filepath.Join(home, ".transfer-operation.lock"), desktopTransferLockPath(home), filepath.Join(home, ".protection.lock")} {
		if !locks.acquire(path, true) {
			return unknown
		}
	}
	result := runeRecovery{SchemaVersion: 1, Backup: runeBackup(home), SetupPending: runeSetup(home, &locks), UninstallPending: runeUninstall(home)}
	if !locks.unchanged() {
		return unknown
	}
	return result
}

func runeBackup(home string) string {
	pending, err := transferExists(filepath.Join(home, transferTransactionDir))
	if err != nil || !runeDirectory(filepath.Join(home, transferTransactionDir)) {
		return "unknown"
	}
	if pending {
		return "recovery"
	}
	if !runeRegular(filepath.Join(home, transferServicesFile)) {
		return "unknown"
	}
	services, err := readTransferServices(home)
	if err != nil {
		return "unknown"
	}
	if len(services) > 0 {
		return "recovery"
	}
	if !runeRegular(filepath.Join(home, "desktop-transfer.json")) {
		return "unknown"
	}
	restored, err := transferHasHistory(home)
	if err != nil {
		return "unknown"
	}
	if restored {
		return "restored"
	}
	return "clear"
}

func runeSetup(home string, locks *runeReadLocks) *bool {
	root := setuptransaction.Root(home)
	if !runeDirectory(root) || !locks.acquire(filepath.Join(root, "lock"), false) {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			// Finder and Explorer can add metadata beside the journals.
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() || exportFileLinked(filepath.Join(root, entry.Name()), info) {
				return nil
			}
			continue
		}
		dir, err := setuptransaction.Path(home, entry.Name())
		if err != nil || !entry.IsDir() || isLinkLike(dir) ||
			!locks.acquire(filepath.Join(dir, "operation.lock"), false) ||
			!locks.acquire(filepath.Join(dir, "lock"), false) ||
			!runeRegular(filepath.Join(dir, "journal.json")) {
			return nil
		}
	}
	// Preserve setup's treatment of an unreadable journal as pending.
	doc, err := setupPending()
	pending, ok := doc["recovery_required"].(bool)
	if err != nil || !ok {
		return nil
	}
	return &pending
}

// This is the protection coordinator's checkpoint only. Older interrupted
// uninstalls can also appear as resuming. Disambiguating them would require
// service and administrator-plan checks outside this read-only probe.
func runeUninstall(home string) *bool {
	if !runeDirectory(protectionRoot(home)) || !runeRegular(protectionStatePath(home)) {
		return nil
	}
	state, err := readProtection(home)
	if err != nil || state != nil && state.Phase == "resuming" {
		return nil
	}
	pending := state != nil && state.Phase == "uninstalling"
	return &pending
}

// Check ancestors first so even a missing profile under a redirect is refused.
func runeDirectory(path string) bool {
	if parent := filepath.Dir(path); parent != path && !runeDirectory(parent) {
		return false
	}
	info, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist) || err == nil && info.IsDir() && !isLinkLike(path)
}

func runeRegular(path string) bool {
	info, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist) || err == nil && info.Mode().IsRegular() && info.Size() <= 4<<20 && !exportFileLinked(path, info)
}

// Never use the writer constructors here. Their create-on-demand behavior
// would change an empty profile merely by opening the desktop.
type runeReadLocks struct {
	held   map[*flock.Flock]os.FileInfo
	absent []string
}

func (l *runeReadLocks) acquire(path string, private bool) bool {
	info, err := desktopRuntimeFileInfo(path)
	if errors.Is(err, os.ErrNotExist) {
		l.absent = append(l.absent, path)
		return true
	}
	if err != nil || !info.Mode().IsRegular() || exportFileLinked(path, info) || private && runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return false
	}
	lock := flock.New(path, flock.SetFlag(os.O_RDONLY))
	ok, err := lock.TryRLock()
	if err != nil || !ok {
		_ = lock.Close()
		return false
	}
	if l.held == nil {
		l.held = make(map[*flock.Flock]os.FileInfo)
	}
	l.held[lock] = info
	return true
}

func (l *runeReadLocks) unchanged() bool {
	for lock, before := range l.held {
		path := lock.Path()
		after, err := desktopRuntimeFileInfo(path)
		if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() ||
			before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || exportFileLinked(path, after) {
			return false
		}
	}
	for _, path := range l.absent {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func (l *runeReadLocks) close() {
	for lock := range l.held {
		_ = lock.Close()
	}
}
