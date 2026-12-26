package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ErrUnsupported is returned on platforms without a verified filesystem implementation.
var ErrUnsupported = errors.New("storage cleanup unavailable on this platform")

// Item is one thing in the trash: what it was, where it was, and when it is
// purged.
type Item struct {
	RestoreIntent *Entry    `json:"restore_intent,omitempty"`
	OperationID   string    `json:"operation_id,omitempty"`
	ID            string    `json:"id"`
	OriginalPath  string    `json:"original_path"`
	Kind          string    `json:"kind"` // file, dir or link
	Via           string    `json:"via"`  // scratch, write, shell or mktemp
	Provider      string    `json:"provider"`
	SessionID     string    `json:"session_id"`
	SessionKey    string    `json:"session_key"`
	TrashedAt     time.Time `json:"trashed_at"`
	Bytes         int64     `json:"bytes"`
	// PurgeAt is when the purge removes it, from the retention in force; it
	// is filled in when listed, not stored.
	// RestoreOnly is written before a move. It stays set if the move or its
	// verification was interrupted, so the item can be recovered but not purged.
	RestoreOnly bool       `json:"restore_only,omitempty"`
	PurgeAt     *time.Time `json:"purge_at,omitempty"`
}

// ViaScratch is the evidence for a session's own scratch folder.
const ViaScratch = "scratch"

const (
	itemMeta = "item.json"
	itemData = "data"
	// leftRestored marks an entry the developer restored: never moved again.
	leftRestored = "restored"
)

func (s *Store) itemDir(id string) string { return filepath.Join(s.trashDir(), id) }

func validID(id string) bool {
	// 20261207T101112Z-0a1b2c3d
	if len(id) != 25 || id[8] != 'T' || id[15] != 'Z' || id[16] != '-' {
		return false
	}
	for i, c := range id {
		switch {
		case i == 8 || i == 15 || i == 16:
		case c >= '0' && c <= '9', i > 16 && c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}

func newID(now time.Time) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return now.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:])
}

// CleanupAsk lists what the session created outside its scratch folder that
// is still there, unless the agent was already asked.
func (s *Store) CleanupAsk(provider, session string) ([]Entry, error) {
	if !Supported {
		return nil, nil
	}
	sess, err := s.Session(provider, session)
	if err != nil || sess == nil || sess.Asked || !s.cleanupOn() {
		return nil, err
	}
	g := s.guardFor(sess)
	var out []Entry
	for _, e := range sess.Entries {
		if e.Trashed != "" || e.Left == leftRestored {
			continue
		}
		if z, _ := g.zone(e.Path); z != zoneTemp && z != zoneElsewhere {
			continue
		}
		if id, err := lstatIdent(e.Path); err != nil || !e.matches(id) {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// MarkAsked records that the agent was asked.
func (s *Store) MarkAsked(provider, session string) error {
	return s.update(provider, session, false, func(sess *Session) error {
		if sess != nil {
			sess.Asked = true
		}
		return nil
	})
}

// CollectResult is what one SessionEnd moved and left.
type CollectResult struct {
	SchemaVersion int     `json:"schema_version"`
	SessionKey    string  `json:"session_key"`
	Trashed       []Item  `json:"trashed"`
	Left          []Entry `json:"left"`
}

// CollectGeneration records a provider end signal. A resumed session
// invalidates earlier dispatches. SessionEnd alone grants no release.
func (s *Store) CollectGeneration(provider, session string, generation uint64) (CollectResult, error) {
	res := CollectResult{SchemaVersion: SchemaVersion, SessionKey: Key(provider, session), Trashed: []Item{}, Left: []Entry{}}
	if !Supported {
		return res, ErrUnsupported
	}
	if generation == 0 {
		return res, errors.New("storage: missing run generation")
	}
	err := s.updateMaintenance(provider, session, false, func(sess *Session) error {
		if sess == nil || generation != sess.Generation || sess.EndedAt != nil {
			return nil
		}
		cfg, err := s.LoadConfig()
		if err != nil || !cfg.Cleanup {
			return err
		}
		now := s.now()
		sess.EndedAt = &now
		return nil
	})
	return res, err
}

// Collect ends the session: what is left of its scratch folder, and each
// path it created under a temporary folder that is still the file it
// created, moves to the trash. Paths created elsewhere are left where they
// are and reported.
func (s *Store) Collect(provider, session string) (CollectResult, error) {
	res := CollectResult{SchemaVersion: SchemaVersion, SessionKey: Key(provider, session), Trashed: []Item{}, Left: []Entry{}}
	if !Supported {
		return res, ErrUnsupported
	}
	if !s.cleanupOn() {
		return res, nil
	}
	err := s.updateMaintenance(provider, session, false, func(sess *Session) error {
		if sess == nil || sess.Keep || sess.Generation != 1 || len(sess.Pending) > 0 || len(sess.Operations) > 0 {
			return nil
		}
		now := s.now()
		sess.EndedAt = &now
		g := s.guardFor(sess)
		order := make([]int, len(sess.Entries))
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(a, b int) bool { return len(sess.Entries[order[a]].Path) < len(sess.Entries[order[b]].Path) })
		for _, i := range order {
			e := &sess.Entries[i]
			if e.Trashed != "" || e.Left == leftRestored {
				continue
			}
			if anc := trashedAncestor(sess, e.Path); anc != "" {
				e.Trashed, e.Left = anc, ""
				continue
			}
			z, why := g.zone(e.Path)
			switch {
			case z == zoneProtected:
				e.Left = "protected: " + why
			case !movable(z):
				e.Left = "kept: created outside the temporary folders"
			}
			if !movable(z) {
				res.Left = append(res.Left, *e)
				continue
			}
			id, err := lstatIdent(e.Path)
			if errors.Is(err, fs.ErrNotExist) {
				e.Left = "gone"
				continue
			}
			if err != nil || !e.matches(id) {
				e.Left = errChanged.Error()
				res.Left = append(res.Left, *e)
				continue
			}
			item, err := s.trashPath(sess, e.Path, &id, e.Via, now)
			if err != nil {
				e.Left = err.Error()
				res.Left = append(res.Left, *e)
				continue
			}
			e.Trashed, e.Left = item.ID, ""
			res.Trashed = append(res.Trashed, item)
		}
		if sc := sess.ScratchDir; sc != "" && !contains(sess.restored(), sc) {
			if z, _ := g.zone(sc); z == zoneScratch && filepath.Dir(sc) == resolveDir(s.scratchBase()) {
				if item, moveErr := s.collectScratch(sess, sc, now); moveErr != nil {
					sess.CollectionError = "scratch move failed"
					res.Left = append(res.Left, Entry{Path: sc, Kind: "dir", Via: ViaScratch, Left: sess.CollectionError})
					return nil
				} else if item.ID != "" {
					res.Trashed = append(res.Trashed, item)
				}
			}
		}
		sess.CollectionError = ""
		sess.Collected = &now
		return nil
	})
	return res, err
}

func (sess *Session) restored() []string {
	var out []string
	for _, e := range sess.Entries {
		if e.Left == leftRestored {
			out = append(out, e.Path)
		}
	}
	if sess.ScratchRestored {
		out = append(out, sess.ScratchDir)
	}
	return out
}

// collectScratch trashes the scratch folder when anything is in it, and
// removes it when it is empty (the tmp folder Begin made included).
func (s *Store) collectScratch(sess *Session, sc string, now time.Time) (Item, error) {
	id, err := lstatIdent(sc)
	if errors.Is(err, fs.ErrNotExist) {
		return Item{}, nil
	}
	if err != nil || sess.ScratchIdentity == nil || !sess.ScratchIdentity.matches(id) || id.Kind != "dir" || id.Uid != ownUID() || resolveDir(sc) != sc || sc != filepath.Join(resolveDir(s.scratchBase()), sess.Key) {
		return Item{}, errChanged
	}
	if tmp := filepath.Join(sc, "tmp"); resolveDir(tmp) == tmp && empty(tmp) {
		_ = os.Remove(tmp)
	}
	if empty(sc) {
		return Item{}, os.Remove(sc)
	}
	return s.trashPath(sess, sc, &id, ViaScratch, now)
}

func empty(dir string) bool {
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	return len(names) == 0 && errors.Is(err, io.EOF)
}

func trashedAncestor(sess *Session, p string) string {
	for _, e := range sess.Entries {
		if e.Trashed != "" && e.Kind == "dir" && strictlyWithin(p, e.Path) {
			return e.Trashed
		}
	}
	return ""
}

// trashPath moves path into a new trash item, recording where it was first.
func (s *Store) trashPath(sess *Session, path string, want *ident, via string, now time.Time) (Item, error) {
	if resolveDir(s.trashDir()) != s.trashDir() {
		return Item{}, errChanged
	}
	if err := os.MkdirAll(s.trashDir(), 0o700); err != nil {
		return Item{}, err
	}
	item := Item{ID: newID(now), OriginalPath: path, Kind: want.Kind, Via: via, Provider: sess.Provider,
		SessionID: sess.SessionID, SessionKey: sess.Key, TrashedAt: now, RestoreOnly: true}
	dir := s.itemDir(item.ID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return Item{}, err
	}
	if err := writeItem(dir, item); err != nil {
		os.RemoveAll(dir)
		return Item{}, err
	}
	if err := moveExact(path, want, dir, itemData); err != nil {
		if _, statErr := os.Lstat(filepath.Join(dir, itemData)); errors.Is(statErr, fs.ErrNotExist) {
			os.Remove(filepath.Join(dir, itemMeta))
			os.Remove(dir)
			return Item{}, err
		}
		return Item{}, fmt.Errorf("%w; item %s is protected from purge and can be restored from %s", err, item.ID, dir)
	}
	item.Bytes = sizeOf(filepath.Join(dir, itemData))
	item.RestoreOnly = false
	if err := writeItem(dir, item); err != nil {
		return Item{}, fmt.Errorf("could not finalize trash item %s: %w; it remains protected from purge", item.ID, err)
	}
	return item, nil
}

func writeItem(dir string, item Item) error {
	item.PurgeAt = nil
	b, err := json.Marshal(item)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, itemMeta), b)
}

func (s *Store) readItem(id string) (Item, error) {
	var item Item
	b, err := os.ReadFile(filepath.Join(s.itemDir(id), itemMeta))
	if err != nil {
		return item, err
	}
	if err := json.Unmarshal(b, &item); err != nil {
		return item, err
	}
	if item.ID != id {
		return item, fmt.Errorf("storage: trash item %s names another id", id)
	}
	return item, nil
}

// maxSizeWalk bounds how many paths a size count visits.
const maxSizeWalk = 200000

// sizeOf adds up the bytes of p and everything under it, never through a
// link.
func sizeOf(p string) int64 {
	return sizeOfBounded(p, maxSizeWalk)
}

func sizeOfBounded(p string, limit int) int64 {
	var total int64
	n := 0
	_ = filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if n++; n > limit {
			return filepath.SkipAll
		}
		if info, err := d.Info(); err == nil && !d.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// Items lists the trash, oldest first, with each item's purge time.
func (s *Store) Items() ([]Item, error) {
	var incomplete bool
	return s.listItems(&incomplete)
}

func (s *Store) listItems(incomplete *bool) ([]Item, error) {
	ents, err := os.ReadDir(s.trashDir())
	if errors.Is(err, fs.ErrNotExist) {
		return []Item{}, nil
	}
	if err != nil {
		return nil, err
	}
	cfg, _ := s.LoadConfig()
	out := []Item{}
	for _, e := range ents {
		if !e.IsDir() || !validID(e.Name()) {
			continue
		}
		item, err := s.readItem(e.Name())
		if err != nil {
			*incomplete = true
			continue
		}
		if !item.RestoreOnly {
			at := item.TrashedAt.Add(time.Duration(cfg.RetentionDays) * 24 * time.Hour)
			item.PurgeAt = &at
		}
		out = append(out, item)
	}
	// Oldest first; items trashed in the same second (one session's end)
	// by their original path, so a listing reads the same each time.
	sort.Slice(out, func(i, j int) bool {
		if !out[i].TrashedAt.Equal(out[j].TrashedAt) {
			return out[i].TrashedAt.Before(out[j].TrashedAt)
		}
		if out[i].OriginalPath != out[j].OriginalPath {
			return out[i].OriginalPath < out[j].OriginalPath
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// EmptyFilter picks trash items to remove for good. An empty filter picks
// nothing; All picks everything.
type EmptyFilter struct {
	IDs        []string
	SessionKey string
	OlderThan  time.Duration
	All        bool
}

func (f EmptyFilter) picks(item Item, now time.Time) bool {
	if f.All {
		return true
	}
	if len(f.IDs) > 0 && !contains(f.IDs, item.ID) {
		return false
	}
	if f.SessionKey != "" && item.SessionKey != f.SessionKey {
		return false
	}
	if f.OlderThan > 0 && now.Sub(item.TrashedAt) < f.OlderThan {
		return false
	}
	return len(f.IDs) > 0 || f.SessionKey != "" || f.OlderThan > 0
}

// EmptyResult is what Empty or Purge removed for good.
type EmptyResult struct {
	SchemaVersion int       `json:"schema_version"`
	Removed       []string  `json:"removed"`
	Bytes         int64     `json:"bytes"`
	At            time.Time `json:"at"`
}

// Empty removes the picked trash items for good.
func (s *Store) Empty(f EmptyFilter) (EmptyResult, error) {
	return s.emptyContext(context.Background(), f, s.emptyLocked)
}
func (s *Store) emptyContext(ctx context.Context, f EmptyFilter, removeLocked func(Item) error) (EmptyResult, error) {
	now := s.now()
	res := EmptyResult{SchemaVersion: SchemaVersion, Removed: []string{}, At: now}
	items, err := s.Items()
	if err != nil {
		return res, err
	}
	for _, item := range items {
		if !f.picks(item, now) {
			continue
		}
		if item.RestoreOnly {
			if contains(f.IDs, item.ID) {
				return res, fmt.Errorf("trash item %s was not verified; restore it to recover the file", item.ID)
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if err := s.withItemLock(item.ID, func() error {
			fresh, err := s.readItem(item.ID)
			if err != nil {
				return err
			}
			if !f.picks(fresh, now) {
				return errChanged
			}
			return removeLocked(fresh)
		}); err == errKept {
			continue
		} else if err != nil {
			return res, err
		}
		res.Removed = append(res.Removed, item.ID)
		res.Bytes += item.Bytes
	}
	return res, nil
}

var errKept = errors.New("session marked to keep")

// Explicit deletion must report a refusal. Only automatic retention may
// skip a kept session and continue with unrelated items.
func (s *Store) emptyLocked(fresh Item) error {
	err := s.removeUnlessKeptLocked(fresh)
	if err == errKept {
		return errChanged
	}
	return err
}

func (s *Store) removeUnlessKeptLocked(fresh Item) error {
	if fresh.RestoreOnly || fresh.RestoreIntent != nil {
		return errChanged
	}
	if fresh.OperationID != "" {
		sess, err := s.Session(fresh.Provider, fresh.SessionID)
		if err != nil || sess == nil {
			return errChanged
		}
		if sess.Keep {
			return errKept
		}
		for _, op := range sess.Operations {
			if op.ID == fresh.ID && op.State == "moved" && op.verify(filepath.Join(s.itemDir(fresh.ID), itemData)) == nil {
				return s.removeItem(fresh.ID)
			}
		}
		return errChanged
	}
	return s.removeItem(fresh.ID)
}

// removeItem deletes one trash item's folder. It is a real folder in the
// trash (never a link), and RemoveAll does not follow links inside it.
func (s *Store) removeItem(id string) error {
	if !validID(id) {
		return fmt.Errorf("storage: %q is not a trash item", id)
	}
	dir := s.itemDir(id)
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("storage: %s is not a folder; left alone", dir)
	}
	return os.RemoveAll(dir)
}

// PurgeRecord is the last purge.
type PurgeRecord struct {
	At      time.Time `json:"at"`
	Removed int       `json:"removed"`
	Bytes   int64     `json:"bytes"`
	Error   string    `json:"error,omitempty"`
}

// Purge removes trash items older than the retention, and the ledgers of
// sessions that ended longer ago than that. It is what the resource lane's
// tick runs.
func (s *Store) Purge() (PurgeRecord, error) {
	return s.PurgeContext(context.Background())
}
func (s *Store) PurgeContext(ctx context.Context) (PurgeRecord, error) {
	if err := ctx.Err(); err != nil {
		return PurgeRecord{}, err
	}
	now := s.now()
	cfg, configErr := s.LoadConfig()
	if configErr != nil {
		return PurgeRecord{}, configErr
	}
	keep := time.Duration(cfg.RetentionDays) * 24 * time.Hour
	rec := PurgeRecord{At: now}
	res, err := s.emptyContext(ctx, EmptyFilter{OlderThan: keep}, s.removeUnlessKeptLocked)
	rec.Removed, rec.Bytes = len(res.Removed), res.Bytes
	if err != nil {
		rec.Error = err.Error()
	}
	// Missing data can indicate an interrupted restore. Preserve its intent.
	if sessions, serr := s.Sessions(); serr == nil {
		for _, sess := range sessions {
			if ctx.Err() != nil {
				return rec, ctx.Err()
			}
			if sess.EndedAt != nil && now.Sub(*sess.EndedAt) > keep && now.Sub(sess.LastSeen) > keep {
				if pruneErr := s.pruneEnded(sess, now, keep); pruneErr != nil && err == nil {
					err = pruneErr
				}
			}
		}
	}
	if b, merr := json.Marshal(rec); merr == nil && os.MkdirAll(s.Root, 0o700) == nil {
		_ = writeFileAtomic(s.purgePath(), b)
	}
	return rec, err
}

// LastPurge reads the last purge's record (nil when none ran).
func (s *Store) LastPurge() *PurgeRecord {
	b, err := os.ReadFile(s.purgePath())
	if err != nil {
		return nil
	}
	var rec PurgeRecord
	if json.Unmarshal(b, &rec) != nil {
		return nil
	}
	return &rec
}

// AskText is what the agent is told at Stop about what it created, or ""
// for nothing. scratch is the session's scratch folder, which needs no
// asking: it goes to the trash when the session ends.
func AskText(entries []Entry, scratch string) string {
	if len(entries) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("OpenBox: this session created these files and folders outside the repository, and they are still there:")
	const maxLines = 20
	for i, e := range entries {
		if i == maxLines {
			fmt.Fprintf(&b, "\n- and %d more", len(entries)-maxLines)
			break
		}
		p := e.Path
		if len(p) > 300 {
			p = p[:300] + "..."
		}
		fmt.Fprintf(&b, "\n- %s (%s)", p, e.Kind)
	}
	b.WriteString("\nRemove the ones that were only scratch for this task, and keep anything the developer asked for. Remove only these paths; do not touch anything else.")
	b.WriteString(" Preserve uncertain files for review. Developers can restore items already in trash with `openbox storage restore`. Summarize what you removed and kept.")
	return b.String()
}

// StartText is what the agent is told at SessionStart.
func StartText(scratch, tmpdir string) string {
	if scratch == "" {
		return ""
	}
	t := "OpenBox: keep scratch files for this session (notes, logs, downloads, test output, throwaway clones) in " + scratch +
		" rather than in the repository, your home folder or /tmp. Keep reusable work separate from disposable output. OpenBox preserves unclassified files for developer review."
	if tmpdir != "" {
		t += " TMPDIR is set to " + tmpdir + " for your shell commands."
	}
	return t
}
