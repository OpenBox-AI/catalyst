// Package storage keeps the scratch files a coding-agent session leaves
// behind from piling up, without ever touching anything the session did not
// create.
//
// A session is given a scratch folder of its own when it starts. While it
// runs, the files and folders it creates outside its repository are recorded
// in its ledger, but only on positive evidence: a path a write tool created
// (it was absent before the call and present after), or a path under a
// temporary folder that a shell command named, or that mktemp printed, and
// that appeared during that call. Nothing is ever attributed by its age or
// its name. When the agent stops it is asked once to remove what it created;
// the end signal alone cannot release unclassified files. Verified managed
// output goes to recoverable trash before retention can expire.
//
// Moves never follow a link, never replace an existing path, and refuse a
// path inside the session's repository, the developer's home dotfiles, the
// OpenBox home, a temporary folder's own root, or anything not owned by the
// developer's account. The package reaches no server and imports no other
// OpenBox subtree.
package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SchemaVersion is the version of the status, restore and empty JSON the
// desktop reads.
const SchemaVersion = 1

// DefaultRetentionDays is how long a trashed item is kept before the purge
// removes it, unless the developer set another number.
const DefaultRetentionDays = 7

// MaxRetentionDays bounds the setting.
const MaxRetentionDays = 365

// Store is the storage state under an OpenBox home: Root is
// <OpenBox home>/storage.
type Store struct {
	Root string
	// ScratchBase is where session scratch folders are made; empty means
	// DefaultScratchBase(). It is never under the OpenBox home, which the
	// agent may not write.
	ScratchBase string
	// Now is the clock, a variable for tests.
	Now func() time.Time
	// LockWait bounds the wait for a session's ledger; 0 means 1.5 s. Hooks
	// set less.
	LockWait time.Duration
}

// Open is the store of the OpenBox home openboxHome.
func Open(openboxHome string) *Store {
	return &Store{Root: filepath.Join(resolveDir(filepath.Clean(openboxHome)), "storage")}
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Store) sessionsDir() string { return filepath.Join(s.Root, "sessions") }
func (s *Store) trashDir() string    { return filepath.Join(s.Root, "trash") }
func (s *Store) configPath() string  { return filepath.Join(s.Root, "config.json") }
func (s *Store) purgePath() string   { return filepath.Join(s.Root, "purge.json") }

func (s *Store) scratchBase() string {
	if s.ScratchBase != "" {
		return s.ScratchBase
	}
	return DefaultScratchBase()
}

// EnvScratchDir names another folder to make session scratch folders in
// (absolute; tests point it at their own temporary folder).
const EnvScratchDir = "OPENBOX_SCRATCH_DIR"

// DefaultScratchBase is the folder session scratch folders are made in: one
// per account under the system's temporary folder (on macOS $TMPDIR is
// already private to the account), or $OPENBOX_SCRATCH_DIR.
func DefaultScratchBase() string {
	if d := os.Getenv(EnvScratchDir); d != "" && filepath.IsAbs(d) {
		return filepath.Clean(d)
	}
	return filepath.Join(os.TempDir(), "openbox-scratch-"+scratchAccount())
}

// Key is a session's short, file-safe name: the same for every hook of the
// session, and short so a scratch folder used as TMPDIR leaves room for
// unix socket paths under it.
func Key(provider, session string) string {
	sum := sha256.Sum256([]byte(provider + "\x00" + session))
	return hex.EncodeToString(sum[:6])
}

// Config is what the developer may set.
type Config struct {
	FreePercent int `json:"free_percent"`
	CriticalGiB int `json:"critical_gib"`
	TotalGiB    int `json:"total_gib"`
	SessionGiB  int `json:"session_gib"`
	// Cleanup turns the whole feature on: the scratch folder, the record of
	// what a session creates, the ask at Stop and the move at SessionEnd.
	// The trash, restore and purge work either way.
	Cleanup bool `json:"cleanup"`
	// RetentionDays is how long a trashed item is kept.
	RetentionDays int `json:"retention_days"`
	// SessionTmpdir points TMPDIR at the session's scratch folder where the
	// agent's harness lets a hook set its shell environment (Claude Code),
	// so mktemp and friends write there.
	SessionTmpdir bool `json:"session_tmpdir"`
}

// DefaultConfig is the configuration of a store nobody has configured.
func DefaultConfig() Config {
	return Config{FreePercent: 10, CriticalGiB: 25, TotalGiB: 10, SessionGiB: 5, Cleanup: true, RetentionDays: DefaultRetentionDays, SessionTmpdir: true}
}

// LoadConfig reads the configuration; a missing file is the default, and a
// value out of range falls back to its default.
func (s *Store) LoadConfig() (Config, error) {
	c := DefaultConfig()
	b, err := os.ReadFile(s.configPath())
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	var raw struct {
		FreePercent   int   `json:"free_percent"`
		CriticalGiB   int   `json:"critical_gib"`
		TotalGiB      int   `json:"total_gib"`
		SessionGiB    int   `json:"session_gib"`
		Cleanup       *bool `json:"cleanup"`
		RetentionDays *int  `json:"retention_days"`
		SessionTmpdir *bool `json:"session_tmpdir"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return c, fmt.Errorf("storage config: %w", err)
	}
	if raw.SessionGiB > 0 && raw.SessionGiB <= 1048576 {
		c.SessionGiB = raw.SessionGiB
	}
	if raw.TotalGiB > 0 && raw.TotalGiB <= 1048576 {
		c.TotalGiB = raw.TotalGiB
	}
	if raw.CriticalGiB > 0 && raw.CriticalGiB <= 1048576 {
		c.CriticalGiB = raw.CriticalGiB
	}
	if raw.FreePercent > 0 && raw.FreePercent <= 100 {
		c.FreePercent = raw.FreePercent
	}
	if raw.RetentionDays != nil && *raw.RetentionDays >= 1 && *raw.RetentionDays <= MaxRetentionDays {
		c.RetentionDays = *raw.RetentionDays
	}
	if raw.Cleanup != nil {
		c.Cleanup = *raw.Cleanup
	}
	if raw.SessionTmpdir != nil {
		c.SessionTmpdir = *raw.SessionTmpdir
	}
	return c, nil
}

// cleanupOn reports whether cleanup is turned on; an unreadable config is
// unsafe for collection.
func (s *Store) cleanupOn() bool {
	c, err := s.LoadConfig()
	return err == nil && c.Cleanup
}

// SaveConfig writes c, refusing a retention out of range.
func (s *Store) SaveConfig(c Config) error {
	if c.SessionGiB == 0 {
		c.SessionGiB = DefaultConfig().SessionGiB
	}
	if c.SessionGiB < 1 || c.SessionGiB > 1048576 {
		return fmt.Errorf("invalid session_gib budget")
	}
	if c.TotalGiB == 0 {
		c.TotalGiB = DefaultConfig().TotalGiB
	}
	if c.TotalGiB < 1 || c.TotalGiB > 1048576 {
		return fmt.Errorf("invalid total_gib budget")
	}
	if c.CriticalGiB == 0 {
		c.CriticalGiB = DefaultConfig().CriticalGiB
	}
	if c.CriticalGiB < 1 || c.CriticalGiB > 1048576 {
		return fmt.Errorf("invalid critical_gib budget")
	}
	if c.FreePercent == 0 {
		c.FreePercent = DefaultConfig().FreePercent
	}
	if c.FreePercent < 1 || c.FreePercent > 100 {
		return fmt.Errorf("invalid free_percent budget")
	}
	if c.RetentionDays < 1 || c.RetentionDays > MaxRetentionDays {
		return fmt.Errorf("retention must be between 1 and %d days", MaxRetentionDays)
	}
	if err := os.MkdirAll(s.Root, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.configPath(), append(b, '\n'))
}

// writeFileAtomic writes path through a temporary file in its folder and a
// rename, mode 0600.
func writeFileAtomic(path string, b []byte) error {
	return writeFileAtomicWithSync(path, b, (*os.File).Sync)
}

func writeFileAtomicWithSync(path string, b []byte, syncFile func(*os.File) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := syncFile(f); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// within reports whether p is root or under it (both clean and absolute).
func within(p, root string) bool {
	if root == "" || p == "" {
		return false
	}
	if p == root {
		return true
	}
	if root == string(filepath.Separator) {
		return strings.HasPrefix(p, root)
	}
	return strings.HasPrefix(p, root+string(filepath.Separator))
}

// strictlyWithin reports whether p is under root and not root itself.
func strictlyWithin(p, root string) bool { return p != root && within(p, root) }
