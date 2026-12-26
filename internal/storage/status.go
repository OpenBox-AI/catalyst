package storage

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Status is everything `openbox storage status --json` reports, and what the
// desktop's Storage page reads.
type Status struct {
	InventoryVersion int       `json:"inventory_version"`
	ScannedAt        time.Time `json:"scanned_at"`
	Incomplete       bool      `json:"incomplete"`
	UnknownCount     int       `json:"unknown_count"`
	UnknownBytes     int64     `json:"unknown_bytes"`
	PendingBytes     int64     `json:"pending_bytes"`
	ProtectedBytes   int64     `json:"protected_bytes"`
	FailedBytes      int64     `json:"failed_bytes"`
	DiskFreePercent  *int      `json:"disk_free_percent,omitempty"`
	Warnings         []string  `json:"warnings"`
	SchemaVersion    int       `json:"schema_version"`
	Supported        bool      `json:"supported"`
	Config           Config    `json:"config"`
	// TrashBytes estimates logical bytes in trash. LiveBytes includes
	// what sessions hold in scratch folders and recorded paths now.
	TrashBytes int64           `json:"trash_bytes"`
	LiveBytes  int64           `json:"live_bytes"`
	Trash      []Item          `json:"trash"`
	Sessions   []SessionStatus `json:"sessions"`
	LastPurge  *PurgeRecord    `json:"last_purge,omitempty"`
}

// OperationStatus exposes lifecycle evidence without the private manifest.
type OperationStatus struct {
	ID        string     `json:"id"`
	State     string     `json:"state"`
	Bytes     int64      `json:"bytes"`
	Reason    string     `json:"reason,omitempty"`
	UpdatedAt time.Time  `json:"updated_at"`
	NextRetry *time.Time `json:"next_retry,omitempty"`
	Attempts  int        `json:"attempts,omitempty"`
}

type SessionStatus struct {
	Reviewable      bool              `json:"reviewable"`
	Activity        string            `json:"activity"`
	Keep            bool              `json:"keep"`
	Finished        bool              `json:"finished"`
	CollectionError string            `json:"collection_error,omitempty"`
	Operations      []OperationStatus `json:"operations,omitempty"`
	Key             string            `json:"key"`
	Provider        string            `json:"provider"`
	SessionID       string            `json:"session_id"`
	StartedAt       time.Time         `json:"started_at"`
	LastSeen        time.Time         `json:"last_seen"`
	EndedAt         *time.Time        `json:"ended_at,omitempty"`
	ScratchDir      string            `json:"scratch_dir,omitempty"`
	ScratchBytes    int64             `json:"scratch_bytes"`
	Asked           bool              `json:"asked"`
	Tracked         []TrackedStatus   `json:"tracked"`
}

// TrackedStatus is one recorded path.
type TrackedStatus struct {
	Path    string    `json:"path"`
	Kind    string    `json:"kind"`
	Via     string    `json:"via"`
	At      time.Time `json:"at"`
	Exists  bool      `json:"exists"`
	Bytes   int64     `json:"bytes"`
	Movable bool      `json:"movable"` // Legacy manual collection can move this path.
	Trashed string    `json:"trashed,omitempty"`
	Left    string    `json:"left,omitempty"`
}

// Status reads the store. Nothing is changed.
func (s *Store) Status() (Status, error) {
	cfg, configErr := s.LoadConfig()
	st := Status{InventoryVersion: 1, Warnings: []string{}, ScannedAt: s.now(), Incomplete: configErr != nil, SchemaVersion: SchemaVersion, Supported: Supported, Config: cfg, Trash: []Item{}, Sessions: []SessionStatus{}, LastPurge: s.LastPurge()}
	items, err := s.listItems(&st.Incomplete)
	if err != nil {
		return st, err
	}
	st.Trash = items
	for _, it := range items {
		st.TrashBytes += it.Bytes
	}
	sessions, err := s.listSessions(&st.Incomplete)
	if err != nil {
		return st, err
	}
	base := resolveDir(s.scratchBase())
	st.DiskFreePercent = diskFree(base)
	scan := inventory{status: &st, seen: make(map[[2]uint64]bool), known: make(map[string]bool), remaining: maxSizeWalk}
	for _, sess := range sessions {
		ss := SessionStatus{Key: sess.Key, Provider: sess.Provider, SessionID: sess.SessionID, StartedAt: sess.StartedAt,
			LastSeen: sess.LastSeen, EndedAt: sess.EndedAt, ScratchDir: sess.ScratchDir, Asked: sess.Asked, Tracked: []TrackedStatus{}}
		ss.Activity = "recent"
		if sess.EndedAt != nil {
			ss.Activity = "end observed"
		} else if st.ScannedAt.Sub(sess.LastSeen) >= 24*time.Hour {
			ss.Activity = "quiet"
		}
		ss.Keep, ss.Finished, ss.CollectionError = sess.Keep, sess.Finished, sess.CollectionError
		if sess.ScratchIdentity != nil && validKey(sess.Key) && sess.ScratchDir == filepath.Join(base, sess.Key) && scan.match(sess.ScratchDir, *sess.ScratchIdentity) {
			ss.Reviewable = sess.Generation != 0 && !sess.ScratchRestored
			ss.ScratchBytes = scan.measure(sess.ScratchDir)
		}
		held := ss.ScratchBytes
		st.ProtectedBytes += held
		for _, op := range sess.Operations {
			v := OperationStatus{ID: op.ID, State: op.State, Reason: op.Reason, UpdatedAt: op.UpdatedAt, NextRetry: op.NextRetry, Attempts: op.Attempts}
			if validID(op.ID) && op.Root.Path == filepath.Join(base, "operations", op.ID) && scan.match(op.Root.Path, op.Root) {
				v.Bytes = scan.measure(op.Root.Path)
				held += v.Bytes
				switch {
				case !ss.Reviewable || sess.Keep || op.Generation != sess.Generation || !cfg.Cleanup:
					st.ProtectedBytes += v.Bytes
				case op.State == "closed":
					st.PendingBytes += v.Bytes
				case op.State == "retry":
					st.FailedBytes += v.Bytes
				default:
					st.ProtectedBytes += v.Bytes
				}
			}
			ss.Operations = append(ss.Operations, v)
		}
		g := s.guardFor(sess)
		for _, e := range sess.Entries {
			t := TrackedStatus{Path: e.Path, Kind: e.Kind, Via: e.Via, At: e.At, Trashed: e.Trashed, Left: e.Left}
			if e.Trashed == "" {
				if id, err := lstatIdent(e.Path); err == nil && e.matches(id) {
					t.Exists = true
					t.Bytes = scan.measure(e.Path)
					held += t.Bytes
					st.ProtectedBytes += t.Bytes
				}
			}
			z, _ := g.zone(e.Path)
			t.Movable = t.Exists && movable(z) && e.Left != leftRestored
			ss.Tracked = append(ss.Tracked, t)
		}
		st.LiveBytes += held
		if held >= int64(cfg.SessionGiB)<<30 && len(st.Warnings) == 0 {
			st.Warnings = append(st.Warnings, "session")
		}
		st.Sessions = append(st.Sessions, ss)
	}
	if info, err := os.Lstat(s.scratchBase()); err == nil && !info.IsDir() {
		st.Incomplete = true
	} else {
		scan.unmatched(base, false, s.ScratchBase == "" && os.Getenv(EnvScratchDir) != "")
	}
	total := st.LiveBytes + st.TrashBytes
	if total >= int64(cfg.CriticalGiB)<<30 {
		st.Warnings = append(st.Warnings, "critical")
	} else if total >= int64(cfg.TotalGiB)<<30 {
		st.Warnings = append(st.Warnings, "total")
	}
	if st.DiskFreePercent != nil && *st.DiskFreePercent < cfg.FreePercent {
		st.Warnings = append(st.Warnings, "disk")
	}
	return st, nil
}

type inventory struct {
	status    *Status
	seen      map[[2]uint64]bool
	known     map[string]bool
	remaining int
}

func (i *inventory) match(path string, e Entry) bool {
	if e.Path != path || resolveDir(path) != path {
		return false
	}
	id, err := lstatIdent(path)
	if err != nil || id.Kind != "dir" || !e.matches(id) {
		return false
	}
	i.known[path] = true
	return true
}

func (i *inventory) unmatched(base string, operations, custom bool) {
	children, err := os.ReadDir(base)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		i.status.Incomplete = true
	}
	for _, child := range children {
		p := filepath.Join(base, child.Name())
		if i.known[p] {
			continue
		}
		if !child.IsDir() {
			if child.Type()&os.ModeSymlink != 0 {
				i.status.Incomplete = true
			}
			continue
		}
		if !operations && child.Name() == "operations" {
			i.unmatched(p, true, custom)
			continue
		}
		if custom && ((!operations && !validKey(child.Name())) || (operations && !validID(child.Name()))) {
			i.status.Incomplete = true
			continue
		}
		i.status.UnknownCount++
		n := i.measure(p)
		i.status.UnknownBytes += n
		i.status.LiveBytes += n
	}
}

// Share an entry budget and file identities across the entire snapshot.
func (i *inventory) measure(root string) int64 {
	var n int64
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if i.remaining <= 0 {
			i.status.Incomplete = true
			return filepath.SkipAll
		}
		i.remaining--
		if err != nil {
			i.status.Incomplete = true
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			i.status.Incomplete = true
			return nil
		}
		id, err := lstatIdent(path)
		if err != nil || id.Kind != "file" {
			i.status.Incomplete = true
			return nil
		}
		k := [2]uint64{id.Dev, id.Ino}
		if id.Ino != 0 && i.seen[k] {
			return nil
		}
		i.seen[k] = true
		n += info.Size()
		return nil
	})
	if err != nil {
		i.status.Incomplete = true
	}
	return n
}
