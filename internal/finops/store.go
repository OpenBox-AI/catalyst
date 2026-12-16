package finops

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/durablefs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Store struct {
	readVersion     int
	verifyOnly      bool
	upgradeStep     func(string) error
	maintenanceStep func(string) error
	migrationStep   func(string) error
	dir             string
	storePath       string
	now             func() time.Time
	retentionDays   int
	aggregateDays   int
	// withoutStore marks the hook path, which never opens the store.
	withoutStore bool
	// interactive marks a person waiting on the answer; see Interactive.
	interactive bool
}

// WithoutStore opens the ledger for the hook path. It never opens the store:
// what needs the store (rebuilding a missing or stale head, starting a ledger
// beside a store that may hold kept history) reports ErrDeferred, and a full
// store (the worker, maintenance, a CLI read) does it instead.
func WithoutStore() Option {
	return func(s *Store) { s.withoutStore = true }
}

// Interactive opens the ledger for a person waiting on the answer: the CLI's
// FinOps verbs, which the desktop runs. The worker takes the writer lock many
// times a pass, so a read that finds it held answers from the last-built
// projection (lastProjection) instead of waiting or failing, and anything
// that cannot (a write, or a read no built projection fits) waits up to
// interactiveLockWait for it. Every other store gives up after quickLockWait,
// so a held lock never holds up a coding hook.
func Interactive() Option {
	return func(s *Store) { s.interactive = true }
}

const (
	quickLockWait       = 25 * time.Millisecond
	interactiveLockWait = 5 * time.Second
)

// Option configures a Store at Open.
type Option func(*Store)

// WithRetention sets how many days raw usage detail is kept and how many days
// its daily aggregates are kept; an aggregate window shorter than the raw one
// is raised to it. The store owns neither value.
func WithRetention(days, aggregateDays int) Option {
	return func(s *Store) { s.retentionDays, s.aggregateDays = days, aggregateDays }
}

type jobIndex struct {
	NotBefore     time.Time  `json:"not_before,omitempty"`
	ClaimedAt     *time.Time `json:"claimed_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	SessionRef    string     `json:"session_ref,omitempty"`
	Provider      string     `json:"provider"`
	Attempts      int        `json:"attempts"`
	Epoch         uint64     `json:"epoch"`
	SessionID     string     `json:"session_id"`
	Project       string     `json:"project"`
	InputRevision uint64     `json:"input_revision"`
	State         string     `json:"state"`
	CreatedAt     time.Time  `json:"created_at"`
}
type control struct {
	RecordedAt           time.Time                    `json:"recorded_at,omitempty"`
	Collections          map[string]CollectionRequest `json:"collections,omitempty"`
	CompletedCollections map[string]time.Time         `json:"completed_collections,omitempty"`
	SessionItems         map[string]string            `json:"session_items,omitempty"`
	JobIndex             map[string]jobIndex          `json:"job_index,omitempty"`
	Candidates           map[string]WorkItem          `json:"candidates,omitempty"`
	Rates                []Rate                       `json:"rates,omitempty"`
	Bindings             map[string]Allocation        `json:"bindings,omitempty"`
	Version              int                          `json:"version"`
	Epoch                uint64                       `json:"epoch"`
	Revision             uint64                       `json:"revision"`
	Settings             Settings                     `json:"settings"`
	Sources              map[string]SourceState       `json:"sources"`
	Observations         int                          `json:"observations"`
	PendingJobs          int                          `json:"pending_jobs"`
	Earliest             *time.Time                   `json:"earliest,omitempty"`
	Partial              bool                         `json:"partial"`
	Health               string                       `json:"health"`
}
type head struct {
	CheckpointStamp string  `json:"checkpoint_stamp"`
	Control         control `json:"control"`
	Sequence        uint64  `json:"sequence"`
	Hash            string  `json:"hash"`
	Offset          int64   `json:"offset"`
	LastStart       int64   `json:"last_start"`
}
type state struct {
	Head         head                        `json:"head"`
	Observations map[string]Observation      `json:"observations"`
	Items        map[string]WorkItem         `json:"items"`
	Allocations  map[string]Allocation       `json:"allocations"`
	Corrections  map[string]correction       `json:"corrections"`
	Operations   map[string]MutationResult   `json:"operations"`
	Jobs         map[string]Job              `json:"jobs"`
	Suggestions  map[string]SuggestionResult `json:"suggestions"`
	Rates        []Rate                      `json:"rates"`
	Aggregates   map[string]aggregate        `json:"aggregates,omitempty"`
}
type patch struct {
	Bindings     map[string]*Allocation `json:"bindings,omitempty"`
	SessionItems map[string]*string     `json:"session_items,omitempty"`
	Items        map[string]*WorkItem   `json:"items,omitempty"`
	Allocations  map[string]*Allocation `json:"allocations,omitempty"`
}
type correction struct {
	Action string         `json:"action"`
	ID     string         `json:"id"`
	Before patch          `json:"before"`
	After  patch          `json:"after"`
	At     time.Time      `json:"at"`
	Result MutationResult `json:"result"`
}
type transaction struct {
	Collection     *CollectionRequest `json:"collection,omitempty"`
	CollectionDone string             `json:"collection_done,omitempty"`
	At             time.Time          `json:"at,omitempty"`
	Kind           string             `json:"kind"`
	Control        *control           `json:"control,omitempty"`
	Observations   []Observation      `json:"observations,omitempty"`
	Source         *SourceState       `json:"source,omitempty"`
	Correction     *correction        `json:"correction,omitempty"`
	Job            *Job               `json:"job,omitempty"`
	Suggestion     *SuggestionResult  `json:"suggestion,omitempty"`
	Patch          *patch             `json:"patch,omitempty"`
	Rates          []Rate             `json:"rates,omitempty"`
	PriceList      *priceList         `json:"price_list,omitempty"`
	Backfill       *backfill          `json:"backfill,omitempty"`
	CacheSplit     *cacheSplit        `json:"cache_split,omitempty"`
	OperationID    string             `json:"operation_id,omitempty"`
	Result         *MutationResult    `json:"result,omitempty"`
	// PackagedRates replaces the packaged rows a ledger keeps with the
	// snapshot a binary embeds, for the models it lists; the downloaded
	// prices are kept.
	PackagedRates *priceList `json:"packaged_rates,omitempty"`
}

func defaultControl() control {
	return control{Rates: PackagedRates(), Version: StorageVersion, Epoch: 1, Settings: Settings{Enabled: true, Suggestions: true, BudgetBytes: BudgetBytes, Timezone: "Local"}, Sources: map[string]SourceState{}, Health: "ok"}
}
func newState() state {
	return state{Head: head{Control: defaultControl()}, Observations: map[string]Observation{}, Items: map[string]WorkItem{}, Allocations: map[string]Allocation{}, Corrections: map[string]correction{}, Operations: map[string]MutationResult{}, Jobs: map[string]Job{}, Suggestions: map[string]SuggestionResult{}, Aggregates: map[string]aggregate{}}
}
func Open(home string, opts ...Option) (*Store, error) {
	if !filepath.IsAbs(home) {
		return nil, fmt.Errorf("%w: home must be absolute", ErrInvalid)
	}
	s := &Store{dir: filepath.Join(home, "finops"), storePath: devconfig.StorePath(home), now: time.Now, retentionDays: DefaultRetentionDays, aggregateDays: DefaultAggregateRetentionDays}
	for _, opt := range opts {
		opt(s)
	}
	if !devconfig.ValidRetentionDays(s.retentionDays) || s.aggregateDays < 1 || s.aggregateDays > devconfig.MaxRetentionDays {
		return nil, fmt.Errorf("%w: retention must be 1–3650 days", ErrInvalid)
	}
	// Aggregates never expire before the raw detail they summarise would.
	s.aggregateDays = max(s.aggregateDays, s.retentionDays)
	if err := safePath(home, true); err != nil {
		return nil, err
	}
	if err := safePath(s.dir, true); err != nil {
		return nil, err
	}
	return s, nil
}
func (s *Store) Close() error { return nil }

// retentionCutoff is the start of the oldest UTC day raw usage detail is kept
// for: the window rolls by whole days, as every local store's does.
func (s *Store) retentionCutoff() time.Time {
	return devconfig.RetentionStartDay(s.now(), s.retentionDays)
}

// RetentionCutoff is the oldest source time the store still records raw.
func (s *Store) RetentionCutoff() time.Time { return s.retentionCutoff() }
func safePath(path string, dir bool) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || (dir && !info.IsDir()) || (!dir && !info.Mode().IsRegular()) {
		return fmt.Errorf("%w: unsafe path %s", ErrUnavailable, path)
	}
	return nil
}
func (s *Store) withLock(fn func() error) error { return s.withLockMode(true, s.lockWait(), fn) }
func (s *Store) withExistingLock(fn func() error) error {
	return s.withLockMode(false, s.lockWait(), fn)
}
func (s *Store) lockWait() time.Duration {
	if s.interactive {
		return interactiveLockWait
	}
	return quickLockWait
}

// readUnderLock runs read under the writer lock. On an interactive store
// that finds the lock held, stale answers from the last-built projection
// instead, and only when it reports false does the read wait for the lock.
func (s *Store) readUnderLock(read func() error, stale func() bool) error {
	err := s.withLockMode(true, quickLockWait, read)
	if !s.interactive || !errors.Is(err, ErrBusy) {
		return err
	}
	if stale() {
		return nil
	}
	return s.withLock(read)
}
func (s *Store) withLockMode(create bool, wait time.Duration, fn func() error) error {
	if err := safePath(filepath.Dir(s.dir), true); err != nil {
		return err
	}
	if err := safePath(s.dir, true); err != nil {
		return err
	}
	if create {
		if err := os.MkdirAll(s.dir, 0700); err != nil {
			return err
		}
	} else if _, err := os.Stat(s.dir); err != nil {
		return ErrDisabled
	}
	if err := os.Chmod(s.dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(s.dir, "writer.lock")
	if err := safePath(path, false); err != nil {
		return err
	}
	lock := flock.New(path)
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	ok, err := lock.TryLockContext(ctx, time.Millisecond)
	if !ok && (err == nil || errors.Is(err, context.DeadlineExceeded)) {
		return fmt.Errorf("%w: %w", ErrUnavailable, ErrBusy)
	}
	if err != nil {
		return fmt.Errorf("%w: lock acquisition failed", ErrUnavailable)
	}
	defer lock.Unlock()
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	return fn()
}
func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func (s *Store) read(name string, max int64) ([]byte, error) {
	p := filepath.Join(s.dir, name)
	if err := safePath(p, false); err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() > max {
		return nil, fmt.Errorf("%w: oversized %s", ErrUnavailable, name)
	}
	return os.ReadFile(p)
}
func (s *Store) atomic(name string, b []byte) error {
	p := filepath.Join(s.dir, name)
	if err := safePath(p, false); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, ".stage-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = durablefs.Rename(tmp, p); err != nil {
		return err
	}
	return s.syncDirectory()
}

// size is the ledger's footprint: its folder, without migration backups,
// plus the checkpoint it keeps in the store. Read from checkpoint.ref, so the
// append path never opens the store.
func (s *Store) size() (int64, error) {
	var n int64
	entries, err := os.ReadDir(s.dir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	ref, _, err := s.readRef()
	if err != nil {
		return 0, err
	}
	n += ref.Bytes
	for _, e := range entries {
		if isMigrationBackup(e.Name()) {
			continue
		}
		if e.IsDir() {
			return 0, fmt.Errorf("%w: unexpected directory", ErrUnavailable)
		}
		i, err := e.Info()
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if !i.Mode().IsRegular() {
			return 0, ErrUnavailable
		}
		n += i.Size()
	}
	return n, nil
}
func validID(v string) bool {
	return len(v) > 0 && len(v) <= 512 && !strings.ContainsAny(v, "\x00\n\r")
}
func checkEpoch(c control, epoch uint64) error {
	if c.Epoch != epoch {
		return ErrEpoch
	}
	return nil
}
func (s *Store) Status() (Status, error) {
	if _, err := os.Lstat(s.dir); os.IsNotExist(err) {
		return s.statusOf(defaultControl(), 0), nil
	} else if err != nil {
		return Status{}, err
	}
	var out Status
	status := func(h head) error {
		n, err := s.size()
		if err != nil {
			return err
		}
		out = s.statusOf(h.Control, n)
		out.Sequence = h.Sequence
		if marker := s.health(); marker != "" {
			out.Health = marker
			out.Partial = true
		}
		return nil
	}
	err := s.readUnderLock(func() error {
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		return status(h)
	}, func() bool {
		db, meta, err := s.lastProjection()
		if err != nil {
			return false
		}
		db.Close()
		return status(meta.Head) == nil
	})
	return out, err
}

// statusOf reports the effective settings: collection and suggestions are
// always on and retention is the caller's, whatever an older store persisted.
func (s *Store) statusOf(c control, n int64) Status {
	c.Settings.Enabled, c.Settings.Suggestions, c.Settings.RetentionDays = true, true, s.retentionDays
	pendingCollections := 0
	for _, req := range c.Collections {
		if req.Epoch == c.Epoch {
			pendingCollections++
		}
	}
	return Status{PendingCollections: pendingCollections, Version: Version, Epoch: c.Epoch, Revision: c.Revision, Settings: c.Settings, Bytes: n, CapacityWarning: n >= BudgetBytes*8/10, MaintenanceDue: n >= BudgetBytes/2, EarliestAvailable: c.Earliest, Partial: c.Partial, Health: c.Health, Observations: c.Observations, PendingJobs: c.PendingJobs}
}
func decode(b []byte, v any) error {
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%w: malformed state: %v", ErrUnavailable, err)
	}
	return nil
}

// Exists reports whether local ledger authority exists, without creating files.
func Exists(home string) bool { return hasAuthority(filepath.Join(home, "finops")) }
func hasAuthority(dir string) bool {
	if safePath(dir, true) != nil {
		return false
	}
	for _, name := range []string{"head.json", checkpointRefName, "checkpoint.json.gz", "journal.jsonl", "epoch.json"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// Ensure creates the ledger if no authority exists yet. Collection is always
// on, so the first collector materialises the store rather than waiting for an
// explicit enable.
func (s *Store) Ensure() error {
	return s.withLock(func() error { _, err := s.materialize(); return err })
}

// materialize runs under the writer lock. A ledger folder with no authority
// adopts the history a kept store holds; otherwise a new ledger starts at a
// random epoch so a late writer still holding a purged store's epoch is
// fenced out. The hook path cannot look inside the store, so beside one it
// starts nothing and leaves that to a full store.
func (s *Store) materialize() (bool, error) {
	if hasAuthority(s.dir) {
		return false, nil
	}
	if s.withoutStore {
		if _, err := os.Lstat(s.storePath); err == nil {
			return false, ErrDeferred
		} else if !os.IsNotExist(err) {
			return false, err
		}
	} else if adopted, err := s.adoptStore(); err != nil || adopted {
		return adopted, err
	}
	epoch, err := randomEpoch()
	if err != nil {
		return false, err
	}
	b, err := json.Marshal(epochFence{Epoch: epoch})
	if err != nil {
		return false, err
	}
	if err = s.atomic("epoch.json", b); err != nil {
		return false, err
	}
	return true, s.clearFiles(freshState(epochFence{Epoch: epoch}))
}
func randomEpoch() (uint64, error) {
	var seed [8]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return 0, err
	}
	return (binary.BigEndian.Uint64(seed[:]) & ((1 << 52) - 1)) + 2, nil
}

// adoptFreshEpoch lets a request built from the Status of a store that did not
// exist yet (which reports defaultControl's epoch) address the store this call
// just created.
func adoptFreshEpoch(created bool, requested, current uint64) uint64 {
	if created && requested == defaultControl().Epoch {
		return current
	}
	return requested
}

func controlUpdate(c control) *control {
	c.Sources = nil
	c.JobIndex = nil
	c.Candidates = nil
	c.Rates = nil
	c.Collections = nil
	c.CompletedCollections = nil
	// Bindings and session items change only through a transaction's patch,
	// so a transaction's size does not grow with the number of prompts.
	c.Bindings = nil
	c.SessionItems = nil
	return &c
}
