package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/gofrs/flock"
)

// ledgerVersion is the version of a session's ledger file.
// The string encoding makes pre-ownership readers (which expect an
// integer) reject new ledgers instead of silently dropping protection.
const ledgerVersion = "2"

// Bounds that keep one session's ledger small.
const (
	maxEntries      = 500
	maxPending      = 64
	maxCandidates   = 16
	pendingLifetime = 6 * time.Hour
)

// Session is one session's ledger: its scratch folder, the folders it must
// never touch, and what it created outside them.
type Session struct {
	ScratchIdentity *Entry      `json:"scratch_identity,omitempty"`
	CollectionError string      `json:"collection_error,omitempty"`
	Generation      uint64      `json:"generation,omitempty"`
	Finished        bool        `json:"finished,omitempty"`
	Keep            bool        `json:"keep,omitempty"`
	Operations      []Operation `json:"operations,omitempty"`
	Version         string      `json:"version"`
	Key             string      `json:"key"`
	Provider        string      `json:"provider"`
	SessionID       string      `json:"session_id"`
	ScratchDir      string      `json:"scratch_dir,omitempty"`
	Roots           []string    `json:"roots,omitempty"` // the repository working trees: never touched
	StartedAt       time.Time   `json:"started_at"`
	LastSeen        time.Time   `json:"last_seen"`
	EndedAt         *time.Time  `json:"ended_at,omitempty"`
	// Asked is set once the agent has been asked to remove what it created.
	Asked   bool      `json:"asked,omitempty"`
	Entries []Entry   `json:"entries,omitempty"`
	Pending []Pending `json:"pending,omitempty"`
	// Collected is when the session's leftovers were last moved to the trash.
	Collected *time.Time `json:"collected,omitempty"`
	// ScratchRestored is set when the developer restored the scratch folder:
	// it is never moved again.
	ScratchRestored bool `json:"scratch_restored,omitempty"`
}

// Entry is one path the session created, with the evidence for it.
type Entry struct {
	Size    int64  `json:"size,omitempty"`
	ModTime int64  `json:"mod_time,omitempty"`
	Path    string `json:"path"` // its folder resolved, never through a link
	Kind    string `json:"kind"` // file, dir or link
	// Via is the evidence: write (a write tool created it), shell (a shell
	// command named it and it appeared during the call) or mktemp (mktemp
	// printed it and it was born during the call).
	Via        string    `json:"via"`
	At         time.Time `json:"at"`
	Dev        uint64    `json:"dev"`
	Ino        uint64    `json:"ino"`
	Generation string    `json:"generation,omitempty"`
	// Trashed is the trash item it went into, once moved.
	Trashed string `json:"trashed,omitempty"`
	// Left says why SessionEnd left it in place, when it did.
	Left string `json:"left,omitempty"`
}

// matches requires persistent evidence of the same object. A missing
// generation (including a legacy ledger) cannot authorize cleanup.
func (e Entry) matches(id ident) bool {
	return e.Generation != "" && e.Generation == id.Generation && e.Dev == id.Dev &&
		e.Ino == id.Ino && e.Kind == id.Kind && id.Uid == ownUID()
}

// Pending is a tool call seen at PreToolUse, waiting for its PostToolUse:
// the paths it may create that were absent before it ran.
type Pending struct {
	ToolUseID string    `json:"tool_use_id"`
	At        time.Time `json:"at"`
	Via       string    `json:"via"`
	Absent    []string  `json:"absent,omitempty"`
	Mktemp    bool      `json:"mktemp,omitempty"`
}

func (s *Store) ledgerPath(key string) string {
	return filepath.Join(s.sessionsDir(), key+".json")
}

// lockWait bounds how long a hook waits for a session's ledger.
const lockWait = 1500 * time.Millisecond

// update loads the session's ledger under its lock, lets fn change it, and
// writes it back when fn returns nil. create says whether a missing ledger is
// made (otherwise fn gets nil and nothing is written).
func (s *Store) update(provider, session string, create bool, fn func(*Session) error) error {
	return s.mutate(provider, session, create, true, fn)
}

func (s *Store) updateMaintenance(provider, session string, create bool, fn func(*Session) error) error {
	return s.mutate(provider, session, create, false, fn)
}

// Only ordinary hook activity may use a lighter flush. Check both sides of
// the mutation so removing protection or migrating a ledger also syncs fully.
func (sess *Session) activityOnly() bool {
	return sess.Version == ledgerVersion && len(sess.Operations) == 0 &&
		len(sess.Entries) == 0 && len(sess.Pending) == 0 && !sess.Keep &&
		!sess.Finished && !sess.ScratchRestored && sess.Collected == nil &&
		sess.EndedAt == nil && sess.CollectionError == ""
}

func (s *Store) mutate(provider, session string, create, activity bool, fn func(*Session) error) error {
	if provider == "" || session == "" {
		return errors.New("storage: no session")
	}
	key := Key(provider, session)
	if err := os.MkdirAll(s.sessionsDir(), 0o700); err != nil {
		return err
	}
	lk := flock.New(filepath.Join(s.sessionsDir(), key+".lock"))
	wait := s.LockWait
	if wait <= 0 {
		wait = lockWait
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	ok, err := lk.TryLockContext(ctx, 20*time.Millisecond)
	if err != nil {
		return fmt.Errorf("storage: lock session: %w", err)
	}
	if !ok {
		return errors.New("storage: session ledger is busy")
	}
	defer lk.Unlock()
	sess, err := s.read(key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if sess == nil {
		if !create {
			return fn(nil)
		}
		now := s.now()
		sess = &Session{Version: ledgerVersion, Key: key, Provider: provider, SessionID: session, StartedAt: now}
	}
	if sess.Provider != provider || sess.SessionID != session {
		return errors.New("storage: session key collision; nothing recorded")
	}
	simpleActivity := activity && sess.activityOnly()
	if sess.Version == "1" {
		old, err := os.ReadFile(s.ledgerPath(key))
		if err != nil {
			return err
		}
		if err := writeFileAtomic(s.ledgerPath(key)+".v1", old); err != nil {
			return err
		}
		sess.Version = ledgerVersion
	}
	if err := fn(sess); err != nil {
		return err
	}
	if activity {
		sess.LastSeen = s.now()
	}
	s.prune(sess)
	b, err := json.Marshal(sess)
	if err != nil {
		return err
	}
	if simpleActivity && sess.activityOnly() {
		return writeFileAtomicWithSync(s.ledgerPath(key), b, syncActivity)
	}
	return writeFileAtomic(s.ledgerPath(key), b)
}

func (s *Store) read(key string) (*Session, error) {
	b, err := os.ReadFile(s.ledgerPath(key))
	if err != nil {
		return nil, err
	}
	var header struct {
		Version json.RawMessage `json:"version"`
	}
	if err := json.Unmarshal(b, &header); err != nil {
		return nil, err
	}
	var sess Session
	switch string(header.Version) {
	case "1":
		// Decode the original numeric version separately.
		legacy := struct {
			Version int `json:"version"`
			*Session
		}{Session: &sess}
		if err := json.Unmarshal(b, &legacy); err != nil {
			return nil, err
		}
		sess.Version = "1"
	case `"2"`:
		if err := json.Unmarshal(b, &sess); err != nil {
			return nil, fmt.Errorf("storage: ledger %s: %w", key, err)
		}
	default:
		return nil, errors.New("storage: unsupported ledger version")
	}
	if sess.Key != key || Key(sess.Provider, sess.SessionID) != key {
		return nil, errors.New("storage: inconsistent session key")
	}
	return &sess, nil
}

// prune drops pending calls that never got their PostToolUse and bounds the
// lists.
func (s *Store) prune(sess *Session) {
	now := s.now()
	kept := sess.Pending[:0]
	for _, p := range sess.Pending {
		if now.Sub(p.At) < pendingLifetime {
			kept = append(kept, p)
		}
	}
	sess.Pending = kept
	if n := len(sess.Pending); n > maxPending {
		sess.Pending = sess.Pending[n-maxPending:]
	}
}

// Sessions lists every ledger, newest first. An unreadable ledger is skipped.
func (s *Store) Sessions() ([]*Session, error) {
	var incomplete bool
	return s.listSessions(&incomplete)
}

func (s *Store) listSessions(incomplete *bool) ([]*Session, error) {
	ents, err := os.ReadDir(s.sessionsDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Session
	for _, e := range ents {
		name := e.Name()
		if filepath.Ext(name) != ".json" || !e.Type().IsRegular() {
			continue
		}
		sess, err := s.read(name[:len(name)-len(".json")])
		if err != nil {
			*incomplete = true
			continue
		}
		out = append(out, sess)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out, nil
}

// Session reads one session's ledger by provider and id (nil when none).
func (s *Store) Session(provider, session string) (*Session, error) {
	sess, err := s.read(Key(provider, session))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return sess, err
}

// SessionByKey reads one session's ledger by its key.
func (s *Store) SessionByKey(key string) (*Session, error) {
	if !validKey(key) {
		return nil, fmt.Errorf("storage: %q is not a session key", key)
	}
	sess, err := s.read(key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("storage: no session %s", key)
	}
	return sess, err
}

func validKey(key string) bool {
	if len(key) != 12 {
		return false
	}
	for _, c := range key {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (sess *Session) entryIndex(path string) int {
	for i := range sess.Entries {
		if sess.Entries[i].Path == path {
			return i
		}
	}
	return -1
}

func addRoot(sess *Session, root string) {
	if root == "" {
		return
	}
	for _, r := range sess.Roots {
		if r == root {
			return
		}
	}
	if len(sess.Roots) < 16 {
		sess.Roots = append(sess.Roots, root)
	}
}
