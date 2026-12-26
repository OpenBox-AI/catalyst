package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

var errBusy = errors.New("storage: item in use")

// Lock order is item, session, then a nonblocking operation lock. Never
// unlink a lock file while another process may hold the original inode.
func (s *Store) withItemLock(id string, fn func() error) error {
	if !validID(id) {
		return errChanged
	}
	if err := os.MkdirAll(s.sessionsDir(), 0700); err != nil {
		return err
	}
	l := flock.New(filepath.Join(s.sessionsDir(), "item-"+id+".lock"))
	ok, err := l.TryLock()
	if err != nil {
		return err
	}
	if !ok {
		return errBusy
	}
	defer l.Unlock()
	return fn()
}

// Reconcile visits bounded batches independently of trash expiration. Only
// registered, explicitly closed operations can be released. Never infer an end.
func (s *Store) Reconcile(ctx context.Context) error {
	if !Supported {
		return ErrUnsupported
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	restoreErr := s.recoverRestores(ctx)
	if !s.cleanupOn() {
		return restoreErr
	}
	return errors.Join(restoreErr, s.visitOperations(ctx))
}

func (s *Store) visitOperations(ctx context.Context) error {
	files, err := os.ReadDir(s.sessionsDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	cursor := filepath.Join(s.Root, "reconcile.cursor")
	start, _ := os.ReadFile(cursor)
	end := time.Now().Add(2 * time.Second)
	count := 0
	last := ""
	var first error
	retry := false
	defer func() {
		if retry {
			_ = writeFileAtomic(filepath.Join(s.Root, "retry.pending"), []byte("pending"))
		} else if len(start) == 0 && ctx.Err() == nil {
			_ = os.Remove(filepath.Join(s.Root, "retry.pending"))
		}
	}()
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := file.Name()
		key, ok := strings.CutSuffix(name, ".json")
		if !ok || !validKey(key) || !file.Type().IsRegular() || name <= string(start) {
			continue
		}
		if count >= 128 || time.Now().After(end) {
			return errors.Join(first, writeFileAtomic(cursor, []byte(last)))
		}
		count++
		last = name
		sess, err := s.read(key)
		if err != nil {
			continue
		}
		for _, op := range sess.Operations {
			if err := ctx.Err(); err != nil {
				return err
			}
			if sess.Keep || sess.ScratchRestored {
				break
			}
			if op.State == "retry" && !op.due(s.now()) {
				retry = true
			}
			if !op.due(s.now()) || !validID(op.ID) {
				continue
			}
			if err := s.releaseOperation(sess.Provider, sess.SessionID, op.ID); err != nil {
				retry = true
				if !errors.Is(err, errBusy) && first == nil {
					first = err
				}
			} else if current, err := s.read(key); err == nil {
				for _, next := range current.Operations {
					if next.State == "retry" {
						retry = true
						break
					}
				}
			}
		}
	}
	if len(start) > 0 {
		return errors.Join(first, writeFileAtomic(cursor, nil))
	}
	return first
}

func (op Operation) due(now time.Time) bool {
	return op.State == "closed" || op.State == "retry" && (op.NextRetry == nil || !now.Before(*op.NextRetry))
}

func (s *Store) releaseOperation(provider, session, id string) error {
	return s.withItemLock(id, func() error {
		return s.updateMaintenance(provider, session, false, func(sess *Session) error {
			if sess == nil || sess.Keep || sess.ScratchRestored || !s.cleanupOn() {
				return nil
			}
			for i := range sess.Operations {
				op := &sess.Operations[i]
				if op.ID != id || !op.due(s.now()) {
					continue
				}
				if !s.currentScratch(sess) || op.Generation != sess.Generation || op.Lifetime != "disposable" || op.Root.Path != s.operationDir(id) || op.Root.Via != "producer" {
					op.State, op.Reason = "protected", "ownership"
					return nil
				}
				l := s.operationLock(id)
				ok, err := l.TryLock()
				if err != nil || !ok {
					op.retry(s.now(), "busy")
					return nil
				}
				defer l.Unlock()
				op.UpdatedAt = s.now()
				err = s.moveOperation(sess, op)
				switch {
				case err == nil:
					op.State, op.Reason, op.NextRetry = "moved", "", nil
					now := s.now()
					sess.Collected = &now
				case errors.Is(err, errOperationProtected), errors.Is(err, errChanged), errors.Is(err, errOtherVolume):
					op.State, op.Reason, op.NextRetry = "protected", "verification required", nil
				default:
					op.retry(s.now(), "move failed")
				}
				return nil
			}
			return nil
		})
	})
}

func (op *Operation) retry(now time.Time, reason string) {
	op.Attempts++
	next := now.Add(time.Minute << min(op.Attempts-1, 6))
	op.State, op.Reason, op.NextRetry = "retry", reason, &next
}

// The operation ID is also the durable trash ID. An interrupted move has
// exactly one possible destination. Keep the intent restore-only until both
// the directory and each handed-off output have been verified again.
func (s *Store) moveOperation(sess *Session, op *Operation) error {
	src := op.Root.Path
	dir := s.itemDir(op.ID)
	data := filepath.Join(dir, itemData)
	if resolveDir(filepath.Dir(src)) != filepath.Dir(src) || resolveDir(dir) != dir {
		return errChanged
	}
	g := s.guardFor(sess)
	for _, root := range append(append([]string{}, g.roots...), g.openboxHome, g.userHome) {
		if within(root, src) || root != g.userHome && within(src, root) {
			return errChanged
		}
	}
	if err := os.MkdirAll(s.trashDir(), 0700); err != nil {
		return err
	}
	_, srcErr := os.Lstat(src)
	_, dstErr := os.Lstat(data)
	sourceGone := errors.Is(srcErr, os.ErrNotExist)
	destGone := errors.Is(dstErr, os.ErrNotExist)
	if sourceGone == destGone || srcErr != nil && !sourceGone || dstErr != nil && !destGone {
		return errChanged
	}
	var item Item
	if err := os.Mkdir(dir, 0700); err == nil {
		if sourceGone {
			return errChanged
		}
		item = Item{ID: op.ID, OperationID: op.ID, OriginalPath: src, Kind: "dir", Via: "operation", Provider: sess.Provider, SessionID: sess.SessionID, SessionKey: sess.Key, TrashedAt: s.now(), RestoreOnly: true}
		if err := writeItem(dir, item); err != nil {
			_ = os.Remove(dir)
			return err
		}
	} else if errors.Is(err, os.ErrExist) {
		item, err = s.readItem(op.ID)
		if err != nil || item.OperationID != op.ID || item.SessionKey != sess.Key || item.OriginalPath != src || item.Via != "operation" || item.RestoreIntent != nil {
			return errChanged
		}
	} else {
		return err
	}
	if !sourceGone {
		if !item.RestoreOnly || op.verify(src) != nil || !s.cleanupOn() {
			return errChanged
		}
		id, err := lstatIdent(src)
		if err != nil || !op.Root.matches(id) {
			return errChanged
		}
		if err = moveExact(src, &id, dir, itemData); err != nil {
			return err
		}
	}
	if err := op.verify(data); err != nil {
		return err
	}
	if !item.RestoreOnly {
		return nil
	}
	item.Bytes = 0
	for _, file := range op.Outputs {
		item.Bytes += file.Size
	}
	item.TrashedAt = s.now()
	item.RestoreOnly = false
	return writeItem(dir, item)
}

func (s *Store) ReconcilePending() bool {
	if !s.cleanupOn() {
		b, err := os.ReadFile(filepath.Join(s.Root, "restore.cursor"))
		return err == nil && len(b) > 0
	}
	if _, err := os.Stat(filepath.Join(s.Root, "retry.pending")); err == nil {
		return true
	}
	b, err := os.ReadFile(filepath.Join(s.Root, "reconcile.cursor"))
	if err == nil && len(b) > 0 {
		return true
	}
	b, err = os.ReadFile(filepath.Join(s.Root, "restore.cursor"))
	return err == nil && len(b) > 0
}

func (s *Store) pruneEnded(snapshot *Session, now time.Time, keep time.Duration) error {
	if !validKey(snapshot.Key) {
		return errChanged
	}
	l := flock.New(filepath.Join(s.sessionsDir(), snapshot.Key+".lock"))
	ok, err := l.TryLock()
	if !ok || err != nil {
		return err
	}
	defer l.Unlock()
	sess, err := s.read(snapshot.Key)
	if err != nil {
		return err
	}
	if sess.EndedAt == nil || now.Sub(*sess.EndedAt) <= keep || now.Sub(sess.LastSeen) <= keep || sess.Keep || sess.ScratchRestored || sess.CollectionError != "" || len(sess.Pending) > 0 {
		return nil
	}
	missing := func(p string) bool { _, err := os.Lstat(p); return errors.Is(err, os.ErrNotExist) }
	if sess.ScratchDir != "" && !missing(sess.ScratchDir) {
		return nil
	}
	for _, e := range sess.Entries {
		if e.Left == leftRestored || !missing(e.Path) || e.Trashed != "" && (!validID(e.Trashed) || !missing(s.itemDir(e.Trashed))) {
			return nil
		}
	}
	for _, op := range sess.Operations {
		if op.State != "moved" || !validID(op.ID) || !missing(s.itemDir(op.ID)) || !missing(op.Root.Path) {
			return nil
		}
	}
	path := s.ledgerPath(sess.Key)
	if err := os.Remove(path + ".v1"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Remove(path)
}
