// Package session stores bounded privacy fingerprints for URL identifiers
// seen during a provider session. Input values never enter the state file.
package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// StateVersion is the version of the state file.
const StateVersion = 1

// DirName is the state directory under the safety directory.
const DirName = "sessions"

// LockWait bounds how long an update waits for the session's lock. A
// timeout is ErrLocked.
var LockWait = 500 * time.Millisecond

// ErrLocked is an update that could not take the session's lock in time.
var ErrLocked = errors.New("session state: lock timed out")

// State is the device's per-session privacy state. Unknown fields from an
// earlier build are ignored while persisted URL fingerprints are retained.
type State struct {
	Version    int    `json:"version"`
	SessionRef string `json:"session_ref"`
	// URLIdentifiers are keyed fingerprints of the values the session has
	// seen as a URL's path segment or query value, newest last
	// (RecordURLIdentifiers); never the values.
	URLIdentifiers []string  `json:"url_identifiers,omitempty"`
	Updated        time.Time `json:"updated"`
}

// Path is the state file of sessionRef.
func Path(dir, sessionRef string) string {
	return filepath.Join(dir, DirName, sessionRef+".json")
}

func validate(dir, sessionRef string) error {
	if dir == "" {
		return errors.New("session state: no safety directory")
	}
	if !store.ValidSessionRef(sessionRef) {
		return fmt.Errorf("session state: session_ref %q is not canonical", sessionRef)
	}
	return nil
}

// Update reads the session's state (empty when absent or unreadable),
// applies fn and writes it back, under the session's lock. When fn returns
// an error nothing is written.
func Update(dir, sessionRef string, fn func(*State) error) error {
	if err := validate(dir, sessionRef); err != nil {
		return err
	}
	path := Path(dir, sessionRef)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("session state: %w", err)
	}
	l := flock.New(path+".lock", flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), LockWait)
	defer cancel()
	ok, err := l.TryLockContext(ctx, 2*time.Millisecond)
	if err != nil || !ok {
		return ErrLocked
	}
	defer func() { _ = l.Unlock() }()

	st := load(path, sessionRef)
	if err := fn(&st); err != nil {
		return err
	}
	st.Version, st.SessionRef, st.Updated = StateVersion, sessionRef, time.Now().UTC()
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("session state: encode: %w", err)
	}
	return replace(path, raw)
}

// replace writes raw to a temp file and renames it over path. It does not
// fsync: the counters are advisory, a power failure costs at most the last
// update, and a sync on every tool call would cost more than the rules.
func replace(path string, raw []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return fmt.Errorf("session state: write: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("session state: write: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return fmt.Errorf("session state: write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("session state: write: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("session state: write: %w", err)
	}
	return nil
}

// Load reads the session's state without the lock, for display and tests.
func Load(dir, sessionRef string) (State, error) {
	if err := validate(dir, sessionRef); err != nil {
		return State{}, err
	}
	return load(Path(dir, sessionRef), sessionRef), nil
}

// load reads a state file. A missing, unreadable or foreign file starts the
// session over.
func load(path, sessionRef string) State {
	fresh := State{Version: StateVersion, SessionRef: sessionRef}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fresh
	}
	var st State
	if json.Unmarshal(raw, &st) != nil || st.Version != StateVersion || st.SessionRef != sessionRef {
		return fresh
	}
	return st
}

// Delete removes the session's state, at SessionEnd.
func Delete(dir, sessionRef string) error {
	if err := validate(dir, sessionRef); err != nil {
		return err
	}
	path := Path(dir, sessionRef)
	for _, p := range []string{path, path + ".lock"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("session state: %w", err)
		}
	}
	return nil
}

// GC removes state files (and their locks) not updated within maxAge: a
// session that never sent SessionEnd.
func GC(dir string, maxAge time.Duration, now time.Time) error {
	root := filepath.Join(dir, DirName)
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("session state: %w", err)
	}
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !(strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".json.lock")) {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) <= maxAge {
			continue
		}
		if err := os.Remove(filepath.Join(root, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
