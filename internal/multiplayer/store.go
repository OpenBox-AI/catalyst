// Package multiplayer is the local registry of the developer's own live
// agent sessions, which lets sessions working in the same repository know
// about each other (docs/architecture.md).
//
// Each governed session has one record file, written by its own hooks: who
// it is (provider and session scope), the repository it works in (shared by
// every worktree of that repository), its branch and when it was last
// active. The files a session edits go to a second file beside the record,
// one appended line per edit, so the parallel hooks of one session never
// rewrite each other's work. A session's goal, restrictions and claimed
// areas are not copied here: they are read from its goal memory
// (internal/constraints) when another session is told about it.
//
// Nothing here leaves the machine, and every caller treats a failure as
// "no peers": the registry never decides a hook's answer.
package multiplayer

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/durablefs"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

// SchemaVersion is the record file's version.
const SchemaVersion = 1

const (
	// LiveFor is how long after its last activity a session that never
	// reported its end still counts as live.
	LiveFor = 2 * time.Hour
	// KeepFor is how long a record stays on disk after its session ended or
	// went quiet; older records are removed when any session starts.
	KeepFor = 7 * 24 * time.Hour
	// OverlapWindow is how recent another session's edit of the same file
	// must be for an edit to be warned about.
	OverlapWindow = 30 * time.Minute
	// maxEditsRead bounds how many of a session's newest edits are read.
	maxEditsRead = 200
	// editsCompactAt is the edits file size past which a session start
	// rewrites it down to its newest lines.
	editsCompactAt = 256 << 10
)

// Record is one governed session as the registry keeps it.
type Record struct {
	SchemaVersion int                `json:"schema_version"`
	Scope         sessionstate.Scope `json:"scope"`
	// Repo identifies the repository: its git common directory, which every
	// worktree of it shares, or the checkout itself outside git.
	Repo   string `json:"repo"`
	Branch string `json:"branch,omitempty"`
	// Remote is the repository's origin as the platform names it
	// (CanonicalRepo), the key teammates share it under; "" without one.
	Remote       string     `json:"remote,omitempty"`
	StartedAt    time.Time  `json:"started_at"`
	LastActiveAt time.Time  `json:"last_active_at"`
	EndedAt      *time.Time `json:"ended_at,omitempty"`
	// ToldPeers fingerprints the peer and teammate notes this session was
	// last given, so a prompt repeats them only when something changed.
	ToldPeers string `json:"told_peers,omitempty"`
}

// Key is the record's file stem: the session scope's key.
func (r Record) Key() string { return r.Scope.Key() }

// Live reports whether the session counts as running at now.
func (r Record) Live(now time.Time) bool {
	return r.EndedAt == nil && now.Sub(r.LastActiveAt) < LiveFor
}

// Edit is one file a session changed, relative to its checkout.
type Edit struct {
	Path string    `json:"path"`
	At   time.Time `json:"at"`
	// First is when the session first changed the file, among the edits
	// read; a compacted edits file keeps it, so tenure survives compaction.
	First time.Time `json:"first,omitzero"`
}

// Store is the registry under one OpenBox home.
type Store struct {
	Dir string
	// Now is the clock (tests); time.Now when nil.
	Now func() time.Time
}

// Open is the registry in openboxHome (devconfig.Home).
func Open(openboxHome string) *Store {
	return &Store{Dir: filepath.Join(openboxHome, "multiplayer", "sessions")}
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Clock is the store's current time.
func (s *Store) Clock() time.Time { return s.now() }

var keyName = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s *Store) recordPath(key string) string { return filepath.Join(s.Dir, key+".json") }
func (s *Store) editsPath(key string) string  { return filepath.Join(s.Dir, key+".edits") }

// Load reads one session's record.
func (s *Store) Load(key string) (Record, error) {
	if !keyName.MatchString(key) {
		return Record{}, errors.New("multiplayer: not a session key")
	}
	b, err := os.ReadFile(s.recordPath(key))
	if err != nil {
		return Record{}, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return Record{}, err
	}
	if r.SchemaVersion != SchemaVersion || r.Scope.Key() != key {
		return Record{}, errors.New("multiplayer: record does not match its file")
	}
	return r, nil
}

// Save writes a record whole (write, then rename).
func (s *Store) Save(r Record) error {
	r.SchemaVersion = SchemaVersion
	if err := r.Scope.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, ".rec-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return durablefs.Rename(tmp.Name(), s.recordPath(r.Key()))
}

// Touch records that the session in scope is active now: it creates the
// record on the session's first hook, refreshes the repository and branch,
// and clears an end a resumed session left behind. It returns the record as
// saved.
func (s *Store) Touch(scope sessionstate.Scope) (Record, error) {
	now := s.now()
	r, err := s.Load(scope.Key())
	if err != nil {
		r = Record{Scope: scope, StartedAt: now}
	}
	r.Repo, r.Branch = Identify(scope.Checkout)
	r.Remote = CanonicalRepo(r.Repo)
	r.LastActiveAt = now
	r.EndedAt = nil
	return r, s.Save(r)
}

// End marks the session's record ended. A session with no record is left
// alone.
func (s *Store) End(scope sessionstate.Scope) error {
	r, err := s.Load(scope.Key())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	now := s.now()
	r.EndedAt = &now
	return s.Save(r)
}

// AddEdits appends the files a session just changed. paths are absolute;
// one outside the session's checkout is not recorded.
func (s *Store) AddEdits(scope sessionstate.Scope, paths []string) ([]Edit, error) {
	now := s.now()
	var edits []Edit
	var buf bytes.Buffer
	for _, p := range paths {
		rel, ok := relativeTo(scope.Checkout, p)
		if !ok || slices.ContainsFunc(edits, func(e Edit) bool { return e.Path == rel }) {
			continue
		}
		e := Edit{Path: rel, At: now}
		b, err := json.Marshal(e)
		if err != nil {
			continue
		}
		buf.Write(append(b, '\n'))
		edits = append(edits, e)
	}
	if len(edits) == 0 {
		return nil, nil
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(s.editsPath(scope.Key()), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// One write per call: an append of a few short lines is not interleaved
	// with another hook's append.
	if _, err := f.Write(buf.Bytes()); err != nil {
		return nil, err
	}
	return edits, nil
}

// Edits is a session's newest edits, oldest first, one per path (its latest).
func (s *Store) Edits(key string) []Edit {
	f, err := os.Open(s.editsPath(key))
	if err != nil {
		return nil
	}
	defer f.Close()
	var all []Edit
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e Edit
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Path != "" {
			all = append(all, e)
		}
	}
	if len(all) > maxEditsRead {
		all = all[len(all)-maxEditsRead:]
	}
	latest := map[string]int{}
	var out []Edit
	for _, e := range all {
		first := e.At
		if !e.First.IsZero() && e.First.Before(first) {
			first = e.First
		}
		if i, ok := latest[e.Path]; ok {
			out[i].At = e.At
			if first.Before(out[i].First) {
				out[i].First = first
			}
			continue
		}
		latest[e.Path] = len(out)
		e.First = first
		out = append(out, e)
	}
	slices.SortStableFunc(out, func(a, b Edit) int { return a.At.Compare(b.At) })
	return out
}

// Peer is another session as a session is told about it.
type Peer struct {
	Record
	// Active is the later of the record's last activity and its last edit.
	Active time.Time
	Edits  []Edit
	// Claims are the parts of the repository it claimed in the room.
	Claims []Claim
}

// Peers lists the live sessions in self's repository other than self,
// most recently active first.
func (s *Store) Peers(self Record) []Peer {
	all := s.LiveSessions()
	var out []Peer
	for _, p := range all {
		if p.Key() == self.Key() || p.Repo != self.Repo {
			continue
		}
		out = append(out, p)
	}
	return out
}

// LiveSessions lists every live session on the machine, most recently
// active first.
func (s *Store) LiveSessions() []Peer {
	now := s.now()
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return nil
	}
	var out []Peer
	for _, e := range entries {
		key, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !keyName.MatchString(key) {
			continue
		}
		r, err := s.Load(key)
		if err != nil {
			continue
		}
		edits := s.Edits(key)
		if n := len(edits); n > 0 && edits[n-1].At.After(r.LastActiveAt) {
			r.LastActiveAt = edits[n-1].At
		}
		if !r.Live(now) {
			continue
		}
		out = append(out, Peer{Record: r, Active: r.LastActiveAt, Edits: edits, Claims: s.Claims(key)})
	}
	slices.SortStableFunc(out, func(a, b Peer) int { return b.Active.Compare(a.Active) })
	return out
}

// Overlap is another live session that recently edited a file this
// session just edited.
type Overlap struct {
	SharedFile bool
	Peer       Peer
	Path       string
	At         time.Time
}

// Overlaps compares edits just made by self against the recent edits of
// the other live sessions in its repository.
func (s *Store) Overlaps(self Record, edits []Edit) []Overlap {
	if len(edits) == 0 {
		return nil
	}
	now := s.now()
	files := fileCache{}
	var out []Overlap
	for _, p := range s.Peers(self) {
		for _, pe := range p.Edits {
			if now.Sub(pe.At) > OverlapWindow {
				continue
			}
			for _, e := range edits {
				shared := files.same(self.Scope.Checkout, e.Path, p.Scope.Checkout, pe.Path)
				if shared || e.Path == pe.Path {
					out = append(out, Overlap{Peer: p, Path: e.Path, At: pe.At, SharedFile: shared})
				}
			}
		}
	}
	return out
}

// GC removes records (and their edits) whose session ended or went quiet
// more than KeepFor ago, and compacts this session's edits file when it has
// grown large.
func (s *Store) GC(self string) {
	now := s.now()
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		key, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !keyName.MatchString(key) {
			continue
		}
		r, err := s.Load(key)
		last := r.LastActiveAt
		if err == nil && r.EndedAt != nil {
			last = *r.EndedAt
		}
		if err != nil {
			if fi, ierr := e.Info(); ierr == nil {
				last = fi.ModTime()
			}
		}
		if now.Sub(last) > KeepFor {
			_ = os.Remove(s.recordPath(key))
			_ = os.Remove(s.editsPath(key))
		}
	}
	if keyName.MatchString(self) {
		s.compactEdits(self)
	}
	s.GCRoom()
}

func (s *Store) compactEdits(key string) {
	fi, err := os.Stat(s.editsPath(key))
	if err != nil || fi.Size() < editsCompactAt {
		return
	}
	var buf bytes.Buffer
	for _, e := range s.Edits(key) {
		if b, err := json.Marshal(e); err == nil {
			buf.Write(append(b, '\n'))
		}
	}
	tmp, err := os.CreateTemp(s.Dir, ".edits-*")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return
	}
	if tmp.Close() == nil {
		_ = durablefs.Rename(tmp.Name(), s.editsPath(key))
	}
}

// relativeTo is p relative to root, slash-separated, when p is inside root.
func relativeTo(root, p string) (string, bool) {
	if !filepath.IsAbs(p) {
		return "", false
	}
	rel, err := filepath.Rel(root, filepath.Clean(p))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}
