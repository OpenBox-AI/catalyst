package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Restore serializes with Empty. Persist the exact object and its protection
// before rename. A failed final commit leaves enough evidence to retry.
func (s *Store) Restore(id string) (Item, error) {
	if !Supported {
		return Item{}, ErrUnsupported
	}
	if !validID(id) {
		return Item{}, fmt.Errorf("storage: %q is not a trash item", id)
	}
	var item Item
	err := s.withItemLock(id, func() error {
		var err error
		item, err = s.readItem(id)
		if err != nil {
			return fmt.Errorf("storage: trash item %s: %w", id, err)
		}
		return s.restoreLocked(&item)
	})
	return item, err
}

func (s *Store) restoreLocked(item *Item) error {
	dir := s.itemDir(item.ID)
	data := filepath.Join(dir, itemData)
	target := item.OriginalPath
	if !filepath.IsAbs(target) || resolve(target) != target || resolveDir(dir) != filepath.Join(resolveDir(s.Root), "trash", item.ID) {
		return errors.New("storage: restore path changed")
	}
	if (item.OperationID != "" && item.Via != "operation") || (item.SessionKey != "" && item.SessionKey != Key(item.Provider, item.SessionID)) {
		return errors.New("storage: restore session mismatch")
	}
	if item.RestoreIntent == nil {
		if _, err := os.Lstat(target); err == nil {
			return fmt.Errorf("storage: %s exists again; nothing was replaced and the item stays in the trash", target)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		id, err := lstatIdent(data)
		if err != nil {
			return err
		}
		if id.Uid != ownUID() || id.Kind != item.Kind || id.Generation == "" {
			return errChanged
		}
		entry := operationEntry(target, id, s.now())
		item.RestoreIntent = &entry
		item.RestoreOnly = true
		if err := writeItem(dir, *item); err != nil {
			return err
		}
	}
	if item.RestoreIntent.Path != target || !item.RestoreOnly {
		return errChanged
	}
	// The first commit protects the path even if a collector runs between
	// the rename and the second commit. Recheck under the same lock order.
	if err := s.restorePass(item, false); err != nil {
		return err
	}
	if err := s.restorePass(item, true); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, itemMeta)); err != nil {
		return err
	}
	_ = os.Remove(dir)
	item.RestoreIntent, item.PurgeAt, item.RestoreOnly = nil, nil, false
	return nil
}

func (s *Store) restorePass(item *Item, move bool) error {
	fn := func(sess *Session) error {
		if item.Via == "operation" {
			if sess == nil || item.OperationID != item.ID {
				return errOperationProtected
			}
			lk := s.operationLock(item.ID)
			if ok, err := lk.TryLock(); err != nil || !ok {
				return errOperationProtected
			}
			defer lk.Unlock()
			var found bool
			for i := range sess.Operations {
				op := &sess.Operations[i]
				if op.ID != item.ID {
					continue
				}
				if op.Root.Path != item.OriginalPath || op.Root.Generation != item.RestoreIntent.Generation ||
					op.Root.Dev != item.RestoreIntent.Dev || op.Root.Ino != item.RestoreIntent.Ino {
					return errOperationProtected
				}
				op.State, op.UpdatedAt = "restoring", s.now()
				op.Reason, op.NextRetry = "", nil
				if move {
					op.State = "restored"
				}
				found = true
			}
			if !found {
				return errOperationProtected
			}
		} else if sess != nil {
			if item.Via == ViaScratch {
				if sess.ScratchDir == "" {
					sess.ScratchDir = item.OriginalPath
				}
				if sess.ScratchDir == item.OriginalPath {
					sess.ScratchRestored = true
				}
			}
			protected := sess.ScratchRestored && sess.ScratchDir == item.OriginalPath
			for i := range sess.Entries {
				e := &sess.Entries[i]
				if e.Trashed == item.ID || (e.Trashed == "" && (within(e.Path, item.OriginalPath) || within(item.OriginalPath, e.Path))) {
					e.Trashed, e.Left = "", leftRestored
					protected = protected || e.Path == item.OriginalPath
				}
			}
			// Old retention could remove the ledger while trash still existed.
			if !protected {
				if len(sess.Entries) >= maxEntries {
					return errors.New("storage: no room to record restore protection")
				}
				e := *item.RestoreIntent
				e.Via, e.Left, e.Trashed = item.Via, leftRestored, ""
				sess.Entries = append(sess.Entries, e)
			}
		}
		if !move {
			return nil
		}
		return s.restoreData(item)
	}
	// Some legacy items had no associated ledger.
	if item.Provider == "" && item.SessionID == "" {
		return fn(nil)
	}
	return s.updateMaintenance(item.Provider, item.SessionID, true, fn)
}

func (s *Store) restoreData(item *Item) error {
	target := item.OriginalPath
	parent := filepath.Dir(target)
	data := filepath.Join(s.itemDir(item.ID), itemData)
	src, srcErr := lstatIdent(data)
	dst, dstErr := lstatIdent(target)
	if errors.Is(srcErr, os.ErrNotExist) && dstErr == nil && item.RestoreIntent.matches(dst) {
		return nil // The rename committed before interruption.
	}
	if srcErr != nil || !errors.Is(dstErr, os.ErrNotExist) || !item.RestoreIntent.matches(src) {
		return errors.New("storage: uncertain restore, review the source and destination")
	}
	if _, err := os.Lstat(parent); errors.Is(err, os.ErrNotExist) {
		g := s.guardFor(nil)
		if z, _ := g.zone(target); z != zoneTemp && !strictlyWithin(target, g.scratchBase) {
			return fmt.Errorf("storage: %s no longer exists; restore it by hand from %s", parent, data)
		}
		if err := os.MkdirAll(parent, 0700); err != nil {
			return err
		}
	}
	if resolved, err := filepath.EvalSymlinks(parent); err != nil || resolved != parent {
		return errChanged
	}
	if err := moveExact(data, &src, parent, filepath.Base(target)); err != nil {
		return fmt.Errorf("storage: restore %s: %w", target, err)
	}
	dst, err := lstatIdent(target)
	if err != nil || !item.RestoreIntent.matches(dst) {
		return errChanged
	}
	return nil
}

func (s *Store) recoverRestores(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.trashDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// Advance even past a disputed item. A later sweep can reconsider it
	// without starving the rest of the queue.
	cursor := filepath.Join(s.Root, "restore.cursor")
	start, _ := os.ReadFile(cursor)
	end := time.Now().Add(2 * time.Second)
	count, last := 0, ""
	var first error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return errors.Join(first, err)
		}
		id := entry.Name()
		if !entry.IsDir() || !validID(id) || id <= string(start) {
			continue
		}
		if count >= 128 || time.Now().After(end) {
			return errors.Join(first, writeFileAtomic(cursor, []byte(last)))
		}
		count++
		last = id
		item, err := s.readItem(id)
		if err != nil || item.RestoreIntent == nil {
			continue
		}
		err = s.withItemLock(id, func() error {
			fresh, err := s.readItem(id)
			if err != nil || fresh.RestoreIntent == nil {
				return err
			}
			return s.restoreLocked(&fresh)
		})
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errBusy) && first == nil {
			first = err
		}
	}
	if len(start) != 0 {
		return errors.Join(first, writeFileAtomic(cursor, nil))
	}
	return first
}
