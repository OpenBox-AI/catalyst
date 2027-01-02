package sessionstate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// SchemaVersion is the on-disk envelope version. A file with any other
// version, or one that names another scope, is quarantined, never migrated.
const SchemaVersion = 2

// MaxFileBytes bounds one state file, envelope included.
const MaxFileBytes = 1 << 20

const (
	// lockTimeout bounds a wait for another writer. Writers hold a lock for
	// one read and one write, so only a wedged process reaches it.
	lockTimeout = 3 * time.Second
	// GCMaxAge and GCMaxFiles bound one collection pass.
	GCMaxAge   = 7 * 24 * time.Hour
	GCMaxFiles = 50
)

// ErrUnusable reports a stored file that is unreadable, malformed, of
// another schema version or another scope's. Load leaves it in place;
// Update moves it aside before writing.
var ErrUnusable = errors.New("sessionstate: stored state is unusable")

var (
	stateName = regexp.MustCompile(`^[0-9a-f]{64}\.json$`)
	pinName   = regexp.MustCompile(`^[0-9a-f]{64}\.pin$`)
)

// Store is one provider's sessions directory.
type Store struct{ Dir string }

// StoreFor is the store under the provider's identity directory.
func StoreFor(provider string) (Store, error) {
	if !boundedToken(provider, 64) {
		return Store{}, errors.New("sessionstate: provider is required")
	}
	dir, err := devconfig.IdentityDirFor(provider)
	if err != nil {
		return Store{}, err
	}
	return Store{Dir: filepath.Join(dir, "sessions")}, nil
}

// envelope is the file: the scope and version it was written for, verified
// on every read, around the owner's opaque state.
type envelope struct {
	SchemaVersion int             `json:"schema_version"`
	Scope         Scope           `json:"scope"`
	UpdatedAt     time.Time       `json:"updated_at"`
	State         json.RawMessage `json:"state"`
}

// Entry is one stored session, as List returns it.
type Entry struct {
	Scope     Scope
	UpdatedAt time.Time
	State     json.RawMessage
}

const ruleDecisionPrefix = "rule-decisions-"

func stateStem(s Scope) string {
	if s.RuleDecisionsOnly {
		return ruleDecisionPrefix + s.Key()
	}
	return s.Key()
}

func (st Store) path(s Scope) string { return filepath.Join(st.Dir, stateStem(s)+".json") }
func (st Store) lock(s Scope) string { return filepath.Join(st.Dir, stateStem(s)+".lock") }

// Load reads a session's state without its lock: (nil, nil) when there is
// none, ErrUnusable (wrapped) when the file cannot be this scope's.
func (st Store) Load(s Scope) (json.RawMessage, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	env, err := readEnvelope(st.path(s))
	if err != nil || env == nil {
		return nil, err
	}
	if env.Scope != s {
		return nil, fmt.Errorf("%w: file names another session", ErrUnusable)
	}
	return env.State, nil
}

func readEnvelope(path string) (*envelope, error) {
	raw, err := devconfig.ReadRegular(path, MaxFileBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnusable, err)
	}
	return decodeEnvelope(raw)
}

func decodeEnvelope(raw []byte) (*envelope, error) {
	return decodeEnvelopeWith(raw, Scope.Validate)
}

func decodeEnvelopeWith(raw []byte, validate func(Scope) error) (*envelope, error) {
	var env envelope
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnusable, err)
	}
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing data", ErrUnusable)
	}
	if env.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("%w: schema version %d", ErrUnusable, env.SchemaVersion)
	}
	if err := validate(env.Scope); err != nil || len(env.State) == 0 || !json.Valid(env.State) {
		return nil, fmt.Errorf("%w: invalid scope or state", ErrUnusable)
	}
	return &env, nil
}

// IsStateFile reports whether name is a state file name the store writes.
func IsStateFile(name string) bool { return stateName.MatchString(name) }

// DecodeEntry applies to one state file's bytes the checks List applies: the
// envelope decodes, and its scope's key names the file. ok is false when the
// file is unusable.
func DecodeEntry(name string, b []byte) (Entry, bool) {
	if len(b) > MaxFileBytes {
		return Entry{}, false
	}
	env, err := decodeEnvelope(b)
	if err != nil || env == nil || env.Scope.Key()+".json" != name {
		return Entry{}, false
	}
	return Entry{Scope: env.Scope, UpdatedAt: env.UpdatedAt, State: env.State}, true
}

// UpdateFunc receives the current state (nil when there is none) and, when
// this call had to move an unusable file aside, that file's new name. It
// returns the state to store; returning nil, or the input unchanged, writes
// nothing.
type UpdateFunc func(cur json.RawMessage, quarantined string) (json.RawMessage, error)

// Update runs fn under the session's lock and writes its result atomically,
// 0600, only when it differs from what was stored. When fn fails nothing is
// written and the stored state is returned with the error.
func (st Store) Update(ctx context.Context, s Scope, fn UpdateFunc) (json.RawMessage, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("sessionstate: create %s: %w", st.Dir, err)
	}
	if err := os.Chmod(st.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("sessionstate: protect %s: %w", st.Dir, err)
	}
	lk := flock.New(st.lock(s), flock.SetPermissions(0o600))
	lctx, cancel := context.WithTimeout(ctx, lockTimeout)
	defer cancel()
	locked, err := lk.TryLockContext(lctx, 5*time.Millisecond)
	if err != nil || !locked {
		return nil, fmt.Errorf("sessionstate: lock %s: %w", filepath.Base(st.lock(s)), errors.Join(err, lctx.Err()))
	}
	defer func() { _ = lk.Unlock() }()

	path := st.path(s)
	var cur json.RawMessage
	quarantined := ""
	env, err := readEnvelope(path)
	switch {
	case err != nil:
		quarantined = quarantine(path)
	case env != nil && env.Scope != s:
		quarantined = quarantine(path)
	case env != nil:
		cur = env.State
	}
	next, err := fn(cur, quarantined)
	if err != nil {
		return cur, err
	}
	if next == nil {
		return cur, nil
	}
	if !json.Valid(next) {
		return cur, errors.New("sessionstate: new state is not valid JSON")
	}
	if cur != nil && quarantined == "" && bytes.Equal(cur, next) {
		return cur, nil
	}
	b, err := json.Marshal(envelope{SchemaVersion: SchemaVersion, Scope: s, UpdatedAt: time.Now().UTC().Round(0), State: next})
	if err != nil {
		return cur, err
	}
	if len(b)+1 > MaxFileBytes {
		return cur, errors.New("sessionstate: state exceeds the size limit")
	}
	if err := ctx.Err(); err != nil {
		return cur, err
	}
	if err := atomicfile.Write(path, append(b, '\n'), 0o600); err != nil {
		return cur, fmt.Errorf("sessionstate: write %s: %w", filepath.Base(path), err)
	}
	return next, nil
}

// quarantine moves an unusable file to <name>.corrupt-<unixnano>, 0600, and
// returns the new base name. The content is kept for the developer to
// inspect; it is never read back automatically.
func quarantine(path string) string {
	info, err := os.Lstat(path)
	if err != nil {
		return ""
	}
	dest := fmt.Sprintf("%s.corrupt-%d", path, time.Now().UnixNano())
	if err := os.Rename(path, dest); err != nil {
		// Leave it; the write that follows replaces it, and the caller still
		// learns the state was lost.
		return filepath.Base(path)
	}
	if info.Mode().IsRegular() {
		_ = os.Chmod(dest, 0o600)
	}
	return filepath.Base(dest)
}

// pinPath names the pin of one host session of one agent, wherever it works.
func (st Store) pinPath(s Scope) string {
	sum := sha256.Sum256([]byte(s.Provider + "\x00" + s.AgentID + "\x00" + s.SessionID))
	return filepath.Join(st.Dir, hex.EncodeToString(sum[:])+".pin")
}

// PinCheckout fixes the checkout a session works in at its first sight. The
// first caller's checkout is recorded and every later caller gets the scope
// back with that checkout, whatever directory it reported. A harness whose
// working directory follows an agent that changed directory therefore can
// never move a session's constraints out from under it. The pin is written
// with a link, so two racing first callers agree on one winner.
func (st Store) PinCheckout(s Scope) (Scope, error) {
	pinned, _, err := st.PinCheckoutOnce(s)
	return pinned, err
}

// PinCheckoutOnce also reports whether this caller created the first pin.
func (st Store) PinCheckoutOnce(s Scope) (Scope, bool, error) {
	if err := s.Validate(); err != nil {
		return Scope{}, false, err
	}
	path := st.pinPath(s)
	if pinned, err := readPin(path); err == nil {
		s.Checkout = pinned
		return s, false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Scope{}, false, err
	}
	created, err := createPin(path, s.Checkout+"\n")
	if err != nil {
		return Scope{}, false, err
	}
	pinned, err := readPin(path)
	if err != nil {
		return Scope{}, false, err
	}
	s.Checkout = pinned
	return s, created, nil
}

// Pinned is the scope a hook pinned for s's tool, agent and session id, with
// the checkout the pin records, for a reader that knows only those three. It
// never writes: no pin, or an unusable one, is not found.
func (st Store) Pinned(s Scope) (Scope, bool) {
	checkout, err := readPin(st.pinPath(s))
	if err != nil {
		return Scope{}, false
	}
	s.Checkout = checkout
	if s.Validate() != nil {
		return Scope{}, false
	}
	return s, true
}

// createPin publishes a complete value only if no other hook has won already.
func createPin(path, value string) (bool, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(dir, ".pin-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(value); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func readPin(path string) (string, error) {
	raw, err := devconfig.ReadRegular(path, 8<<10)
	if err != nil {
		return "", err
	}
	p := strings.TrimSuffix(string(raw), "\n")
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsAny(p, "\x00\r\n") {
		return "", fmt.Errorf("%w: malformed checkout pin", ErrUnusable)
	}
	return p, nil
}

// pinHasState reports whether any stored state belongs to the pinned
// session. The pin file names a hash, so the check reads each state's scope.
func (st Store) pinHasState(pin string, entries []fs.DirEntry) bool {
	for _, e := range entries {
		if !e.Type().IsRegular() || !stateName.MatchString(e.Name()) {
			continue
		}
		env, err := readEnvelope(filepath.Join(st.Dir, e.Name()))
		if err == nil && env != nil && (st.pinPath(env.Scope) == pin || st.recordingPath(env.Scope.SessionID) == pin) {
			return true
		}
	}
	return false
}

// Remove deletes one session's state, lock and checkout pin.
func (st Store) Remove(s Scope) error {
	if err := s.Validate(); err != nil {
		return err
	}
	lk := flock.New(st.lock(s), flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), lockTimeout)
	defer cancel()
	if ok, err := lk.TryLockContext(ctx, 5*time.Millisecond); err != nil || !ok {
		if errors.Is(err, fs.ErrNotExist) || os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("sessionstate: lock for removal: %w", errors.Join(err, ctx.Err()))
	}
	defer func() { _ = lk.Unlock() }()
	if err := os.Remove(st.path(s)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Remove(st.lock(s)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Remove(st.pinPath(s)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// List returns every usable session state in the store, newest first, and
// how many state files it skipped as unusable. Files the store did not name
// (another build's layout, quarantined copies) are neither read nor counted.
func (st Store) List() ([]Entry, int, error) {
	entries, err := os.ReadDir(st.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var out []Entry
	skipped := 0
	for _, e := range entries {
		if !e.Type().IsRegular() || !stateName.MatchString(e.Name()) {
			continue
		}
		raw, err := devconfig.ReadRegular(filepath.Join(st.Dir, e.Name()), MaxFileBytes)
		if err != nil {
			skipped++ // vanished, not regular, or too large
			continue
		}
		entry, ok := DecodeEntry(e.Name(), raw)
		if !ok {
			skipped++
			continue
		}
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, skipped, nil
}

// RecentCheckouts is the folders this store's sessions worked in within
// GCMaxAge, newest first. A session's file outlives the session, and one
// excluded from recording has none that List returns.
func (st Store) RecentCheckouts(now time.Time) ([]string, error) {
	entries, _, err := st.List()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if now.Sub(e.UpdatedAt) <= GCMaxAge && !slices.Contains(out, e.Scope.Checkout) {
			out = append(out, e.Scope.Checkout)
		}
	}
	return out, nil
}

// GC deletes at most GCMaxFiles state and orphan lock files untouched for
// GCMaxAge, oldest first. It skips a session whose lock another process
// holds and one keep reports as still owning work (keep may be nil). Files
// the store did not name are never touched. Faults are returned joined; a
// caller on a hook path logs them and carries on.
func (st Store) GC(now time.Time, keep func(Entry) bool) error {
	entries, err := os.ReadDir(st.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	present := map[string]bool{}
	for _, e := range entries {
		present[e.Name()] = true
	}
	type candidate struct {
		stem  string
		state bool
		mtime time.Time
	}
	var old []candidate
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() {
			continue
		}
		stem, isState := strings.TrimSuffix(name, ".json"), strings.HasSuffix(name, ".json")
		if !isState {
			stem = strings.TrimSuffix(name, ".lock")
			if stem == name || present[stem+".json"] {
				continue // not ours, or a lock that goes with its state
			}
		}
		if !stateName.MatchString(strings.TrimPrefix(stem, ruleDecisionPrefix) + ".json") {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < GCMaxAge {
			continue
		}
		old = append(old, candidate{stem, isState, info.ModTime()})
	}
	sort.Slice(old, func(i, j int) bool { return old[i].mtime.Before(old[j].mtime) })
	var faults []error
	removed := 0
	// A pin outlives nothing: once week-old and its session has no state
	// left, it goes. A pin whose state is still stored stays with it.
	for _, e := range entries {
		if removed >= GCMaxFiles {
			break
		}
		if !e.Type().IsRegular() || !(pinName.MatchString(e.Name()) || isRecordingPin(e.Name())) {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < GCMaxAge {
			continue
		}
		if st.pinHasState(filepath.Join(st.Dir, e.Name()), entries) {
			continue
		}
		if err := os.Remove(filepath.Join(st.Dir, e.Name())); err == nil {
			removed++
		}
	}
	for _, c := range old {
		if removed >= GCMaxFiles {
			break
		}
		lockPath := filepath.Join(st.Dir, c.stem+".lock")
		lk := flock.New(lockPath, flock.SetPermissions(0o600))
		ok, err := lk.TryLock()
		if err != nil || !ok {
			continue // in use: not stale after all
		}
		if c.state {
			path := filepath.Join(st.Dir, c.stem+".json")
			// An unreadable or future-version envelope may contain active enforcement.
			// Deleting it would turn a fail-closed read into an unconstrained session.
			if env, err := readEnvelope(path); err != nil || env != nil && keep != nil &&
				keep(Entry{Scope: env.Scope, UpdatedAt: env.UpdatedAt, State: env.State}) {
				_ = lk.Unlock()
				continue
			}
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				faults = append(faults, err)
				_ = lk.Unlock()
				continue
			}
			removed++
		}
		if err := os.Remove(lockPath); err == nil && !c.state {
			removed++
		}
		_ = lk.Unlock()
	}
	return errors.Join(faults...)
}
