package storage

import (
	"os"
	"time"
)

// Status is everything `openbox storage status --json` reports, and what the
// desktop's Storage page reads.
type Status struct {
	SchemaVersion int    `json:"schema_version"`
	Supported     bool   `json:"supported"`
	Config        Config `json:"config"`
	// TrashBytes is what emptying the trash would give back; LiveBytes is
	// what sessions hold in scratch folders and recorded paths now.
	TrashBytes int64           `json:"trash_bytes"`
	LiveBytes  int64           `json:"live_bytes"`
	Trash      []Item          `json:"trash"`
	Sessions   []SessionStatus `json:"sessions"`
	LastPurge  *PurgeRecord    `json:"last_purge,omitempty"`
}

// SessionStatus is one session as the status shows it.
type SessionStatus struct {
	Key          string          `json:"key"`
	Provider     string          `json:"provider"`
	SessionID    string          `json:"session_id"`
	StartedAt    time.Time       `json:"started_at"`
	LastSeen     time.Time       `json:"last_seen"`
	EndedAt      *time.Time      `json:"ended_at,omitempty"`
	ScratchDir   string          `json:"scratch_dir,omitempty"`
	ScratchBytes int64           `json:"scratch_bytes"`
	Asked        bool            `json:"asked"`
	Tracked      []TrackedStatus `json:"tracked"`
}

// TrackedStatus is one recorded path.
type TrackedStatus struct {
	Path    string    `json:"path"`
	Kind    string    `json:"kind"`
	Via     string    `json:"via"`
	At      time.Time `json:"at"`
	Exists  bool      `json:"exists"`
	Bytes   int64     `json:"bytes"`
	Movable bool      `json:"movable"` // SessionEnd moves it to the trash
	Trashed string    `json:"trashed,omitempty"`
	Left    string    `json:"left,omitempty"`
}

// Status reads the store. Nothing is changed.
func (s *Store) Status() (Status, error) {
	cfg, _ := s.LoadConfig()
	st := Status{SchemaVersion: SchemaVersion, Supported: Supported, Config: cfg, Trash: []Item{}, Sessions: []SessionStatus{}, LastPurge: s.LastPurge()}
	items, err := s.Items()
	if err != nil {
		return st, err
	}
	st.Trash = items
	for _, it := range items {
		st.TrashBytes += it.Bytes
	}
	sessions, err := s.Sessions()
	if err != nil {
		return st, err
	}
	for _, sess := range sessions {
		ss := SessionStatus{Key: sess.Key, Provider: sess.Provider, SessionID: sess.SessionID, StartedAt: sess.StartedAt,
			LastSeen: sess.LastSeen, EndedAt: sess.EndedAt, ScratchDir: sess.ScratchDir, Asked: sess.Asked, Tracked: []TrackedStatus{}}
		if sess.ScratchDir != "" {
			if info, err := os.Lstat(sess.ScratchDir); err == nil && info.IsDir() {
				ss.ScratchBytes = sizeOf(sess.ScratchDir)
				st.LiveBytes += ss.ScratchBytes
			}
		}
		g := s.guardFor(sess)
		for _, e := range sess.Entries {
			t := TrackedStatus{Path: e.Path, Kind: e.Kind, Via: e.Via, At: e.At, Trashed: e.Trashed, Left: e.Left}
			if e.Trashed == "" {
				if id, err := lstatIdent(e.Path); err == nil && e.matches(id) {
					t.Exists = true
					t.Bytes = sizeOf(e.Path)
					st.LiveBytes += t.Bytes
				}
			}
			z, _ := g.zone(e.Path)
			t.Movable = t.Exists && movable(z) && e.Left != leftRestored
			ss.Tracked = append(ss.Tracked, t)
		}
		st.Sessions = append(st.Sessions, ss)
	}
	return st, nil
}
