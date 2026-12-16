package finops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// The upgrade backup is authority, never the disposable SQLite projection.
// It survives maintenance and is removed by the user's explicit Clear action.
const upgradeBackupName = "upgrade-v1.json"

var authorityNames = []string{"epoch.json", "head.json", "checkpoint.json.gz", "journal.jsonl", "health.json", "backup.json.gz", "checkpoint-stage.json.gz"}

type authorityFile struct {
	Data []byte `json:"data"`
	Hash string `json:"hash"`
	Mode uint32 `json:"mode"`
}
type authorityBackup struct {
	Version   int                      `json:"version"`
	CreatedAt time.Time                `json:"created_at"`
	Head      head                     `json:"head"`
	Files     map[string]authorityFile `json:"files"`
}

func (s *Store) upgradeBoundary(name string) error {
	if s.upgradeStep != nil {
		return s.upgradeStep(name)
	}
	return nil
}
func sameHead(a, b head) bool {
	aa, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return bytes.Equal(aa, bb)
}
func samePosition(a, b head) bool {
	return a.Control.Epoch == b.Control.Epoch && a.Control.Revision == b.Control.Revision && a.Sequence == b.Sequence && a.Hash == b.Hash
}

// V1 journals retained job details that the v1 cached head did not index.
// Compare the old head shape without discarding the richer replay used for v2.
func sameLegacyHead(a, b head) bool {
	if a.Control.Version != 1 || b.Control.Version != 1 {
		return false
	}
	normalize := func(h head) head {
		h.Control.RecordedAt = time.Time{}
		index := make(map[string]jobIndex, len(h.Control.JobIndex))
		for id, entry := range h.Control.JobIndex {
			entry.NotBefore, entry.ClaimedAt = time.Time{}, nil
			entry.LastError, entry.SessionRef = "", ""
			index[id] = entry
		}
		h.Control.JobIndex = index
		return h
	}
	return sameHead(normalize(a), normalize(b))
}
func (s *Store) readUpgradeBackup() (authorityBackup, error) {
	var b authorityBackup
	raw, err := s.read(upgradeBackupName, BudgetBytes)
	if err != nil {
		return b, err
	}
	if err = unseal(raw, &b); err != nil {
		return b, err
	}
	if b.Version != 1 || b.Head.Control.Version != 1 {
		return b, ErrSchema
	}
	allowed := map[string]bool{}
	for _, name := range authorityNames {
		allowed[name] = true
	}
	for name, f := range b.Files {
		if !allowed[name] || digest(f.Data) != f.Hash || f.Mode != 0600 {
			return b, ErrUnavailable
		}
	}
	return b, nil
}
func (s *Store) removeHead() error {
	if err := safePath(filepath.Join(s.dir, "head.json"), false); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(s.dir, "head.json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	return s.syncDirectory()
}

// UpgradeStorage is explicit: ordinary reads and writes never upgrade v1.
// Operators align and stop old writers before invoking it. The writer lock and
// v2 checkpoint also fence an old process that wakes after the commit point.
func (s *Store) UpgradeStorage() error {
	release, err := s.projectionLease()
	if err != nil {
		return err
	}
	defer release()
	return s.withLock(func() error {
		reader := *s
		reader.verifyOnly = true
		st, err := reader.loadState(0)
		if err == nil {
			backup, e := s.readUpgradeBackup()
			if os.IsNotExist(e) {
				return nil
			}
			if e != nil {
				return e
			}
			if samePosition(st.Head, backup.Head) {
				if e = s.commitCheckpoint(st, projectLabels(st), nil, nil); e != nil {
					return e
				}
			}
			return s.dropProjection()
		}
		if !errors.Is(err, ErrMigration) {
			return err
		}
		reader.readVersion = 1
		st, err = reader.loadState(0)
		if err != nil {
			return err
		}
		raw, err := s.read("head.json", 8<<20)
		var original head
		if err == nil {
			err = unseal(raw, &original)
		}
		if os.IsNotExist(err) {
			// Absence is captured in the backup; the complete chain is authority.
			original = st.Head
		} else if err != nil {
			return err
		}
		if !sameLegacyHead(original, st.Head) {
			return fmt.Errorf("%w: authority head mismatch", ErrUnavailable)
		}
		fence, err := s.fence()
		if err != nil {
			return err
		}
		// The reset fence is a minimum epoch; enable/disable can advance the ledger beyond it.
		if fence > st.Head.Control.Epoch {
			return ErrEpoch
		}
		backup, err := s.readUpgradeBackup()
		if err == nil && !sameHead(backup.Head, st.Head) {
			// No v2 checkpoint was committed. Preserve the earlier attempt and
			// capture the now-current v1 authority instead of requiring Clear.
			raw, e := s.read(upgradeBackupName, BudgetBytes)
			if e != nil {
				return e
			}
			name := "upgrade-v1-" + digest(raw) + ".json"
			if e = s.atomic(name, raw); e != nil {
				return e
			}
			if e = os.Remove(filepath.Join(s.dir, upgradeBackupName)); e != nil {
				return e
			}
			if e = s.syncDirectory(); e != nil {
				return e
			}
			err = os.ErrNotExist
		}
		if os.IsNotExist(err) {
			backup = authorityBackup{Version: 1, CreatedAt: s.now().UTC(), Head: st.Head, Files: map[string]authorityFile{}}
			for _, name := range authorityNames {
				data, e := s.read(name, BudgetBytes)
				if os.IsNotExist(e) {
					continue
				}
				if e != nil {
					return e
				}
				backup.Files[name] = authorityFile{Data: data, Hash: digest(data), Mode: 0600}
			}
			encoded, e := seal(backup)
			if e != nil {
				return e
			}
			n, e := s.size()
			if e != nil {
				return e
			}
			available, e := freeBytes(s.dir)
			if e != nil {
				return e
			}
			reserve := int64(len(encoded))*4 + 1<<20
			if n+reserve > BudgetBytes || available < uint64(reserve) {
				return ErrCapacity
			}
			if e = s.atomic(upgradeBackupName, encoded); e != nil {
				return e
			}
			backup, err = s.readUpgradeBackup()
		}
		if err != nil {
			return err
		}
		if !sameHead(backup.Head, st.Head) {
			return ErrConflict
		}
		if err = s.upgradeBoundary("backup"); err != nil {
			return err
		}
		st.Head.Control.Version = StorageVersion
		st.Head.Offset, st.Head.LastStart = 0, 0
		encoded, err := checkpointBytes(st)
		if err != nil {
			return err
		}
		var verified state
		if err = checkpointDecode(encoded, &verified); err != nil {
			return err
		}
		a, _ := json.Marshal(st)
		b, _ := json.Marshal(verified)
		if !bytes.Equal(a, b) {
			return ErrUnavailable
		}
		if err = s.removeHead(); err != nil {
			return err
		}
		if err = s.upgradeBoundary("head_removed"); err != nil {
			return err
		}
		if err = s.atomic("checkpoint.json.gz", encoded); err != nil {
			return err
		}
		if err = s.upgradeBoundary("committed"); err != nil {
			return err
		}
		if err = s.atomic("journal.jsonl", nil); err != nil {
			return err
		}
		if err = s.upgradeBoundary("pruned"); err != nil {
			return err
		}
		st.Head.CheckpointStamp = s.checkpointStamp()
		if err = s.saveHead(st.Head); err != nil {
			return err
		}
		if err = s.upgradeBoundary("head_saved"); err != nil {
			return err
		}
		return s.dropProjection()
	})
}

// RestoreStorageUpgrade refuses to discard any post-upgrade write or cross a
// clear epoch. Restore the binary set only after this coordinated data rollback.
func (s *Store) RestoreStorageUpgrade() error {
	release, err := s.projectionLease()
	if err != nil {
		return err
	}
	defer release()
	return s.withLock(func() error {
		backup, err := s.readUpgradeBackup()
		if err != nil {
			return err
		}
		reader := *s
		reader.verifyOnly = true
		st, err := reader.loadState(0)
		if errors.Is(err, ErrMigration) {
			reader.readVersion = 1
			st, err = reader.loadState(0)
		}
		if err != nil {
			return err
		}
		fence, err := s.fence()
		if err != nil {
			return err
		}
		if fence > backup.Head.Control.Epoch {
			return ErrEpoch
		}
		if !samePosition(st.Head, backup.Head) {
			return ErrConflict
		}
		if err = s.removeHead(); err != nil {
			return err
		}
		// The v2 checkpoint remains the fence until the complete v1 journal and
		// recovery files are restored. Every old record is covered by that
		// checkpoint. A v2 checkpoint already in the store stays authority until
		// the v1 checkpoint file is back; dropping its reference hands over.
		order := []string{"epoch.json", "journal.jsonl", "health.json", "backup.json.gz", "checkpoint-stage.json.gz", "checkpoint.json.gz", checkpointRefName, "head.json"}
		for _, name := range order {
			if f, ok := backup.Files[name]; ok {
				err = s.atomic(name, f.Data)
			} else {
				p := filepath.Join(s.dir, name)
				if err = safePath(p, false); err != nil {
					return err
				}
				err = os.Remove(p)
				if os.IsNotExist(err) {
					err = nil
				}
			}
			if err != nil {
				return err
			}
		}
		return s.dropProjection()
	})
}
