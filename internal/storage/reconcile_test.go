//go:build darwin || linux

package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func (f *fixture) closedOutput() *Writer {
	f.t.Helper()
	w := f.startWriter()
	mustWrite(f.t, filepath.Join(w.Dir, "payload"), "saved")
	if err := w.Close([]string{"payload"}); err != nil {
		f.t.Fatal(err)
	}
	return w
}

func TestStorageReleaseWithLiveSibling(t *testing.T) {
	f := newFixture(t)
	s := f.store
	sc := f.ledger().ScratchDir
	mustWrite(t, filepath.Join(sc, "payload"), "saved")
	closed := f.closedOutput()
	live := f.startWriter()
	mustWrite(t, filepath.Join(live.Dir, "payload"), "saved")
	for range 2 {
		if err := s.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	items, err := s.Items()
	if err != nil || len(items) != 1 || items[0].ID != closed.id || items[0].RestoreOnly {
		t.Fatalf("items %v %v ledger %+v", items, err, f.ledger())
	}
	requirePayload(t, sc)
	requirePayload(t, live.Dir)
	requirePayload(t, filepath.Join(s.itemDir(closed.id), itemData))
	if f.ledger().EndedAt != nil {
		t.Fatal("release ended session")
	}
	if _, err := s.Restore(closed.id); err != nil {
		t.Fatal(err)
	}
	if err := s.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	requirePayload(t, closed.Dir)
}

func TestStorageReconciliationVetoes(t *testing.T) {
	for _, reason := range []string{"resume", "changed", "keep", "off", "writer", "conflict", "cancelled"} {
		t.Run(reason, func(t *testing.T) {
			f := newFixture(t)
			s := f.store
			w := f.closedOutput()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch reason {
			case "resume":
				if _, _, err := s.Begin(prov, sid, f.repo, f.repo); err != nil {
					t.Fatal(err)
				}
			case "changed":
				mustWrite(t, filepath.Join(w.Dir, "note"), "private")
			case "keep":
				if err := s.updateMaintenance(prov, sid, false, func(sess *Session) error { sess.Keep = true; return nil }); err != nil {
					t.Fatal(err)
				}
			case "off":
				if err := s.SaveConfig(Config{RetentionDays: 7}); err != nil {
					t.Fatal(err)
				}
			case "writer":
				l := s.operationLock(w.id)
				if err := l.Lock(); err != nil {
					t.Fatal(err)
				}
				defer l.Unlock()
			case "conflict":
				mustMkdir(t, filepath.Join(s.itemDir(w.id), itemData))
			case "cancelled":
				cancel()
			}
			if err := s.Reconcile(ctx); err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			requirePayload(t, w.Dir)
			if f.ledger().Operations[0].State == "moved" {
				t.Fatal("protected operation moved")
			}
		})
	}
}

func TestStorageRetryOnce(t *testing.T) {
	f := newFixture(t)
	s := f.store
	w := f.closedOutput()
	lock := s.operationLock(w.id)
	if err := lock.Lock(); err != nil {
		t.Fatal(err)
	}
	if err := s.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	op := f.ledger().Operations[0]
	if op.NextRetry == nil || op.State != "retry" {
		t.Fatalf("%+v", op)
	}
	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := s.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	requirePayload(t, w.Dir)
	s.Now = func() time.Time { return op.NextRetry.Add(time.Second) }
	for range 2 {
		if err := s.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	items, err := s.Items()
	if err != nil || len(items) != 1 || items[0].ID != w.id {
		t.Fatalf("retry %+v %v", items, err)
	}
}

func TestStorageOperationInterruption(t *testing.T) {
	for _, stage := range []string{"intent", "renamed", "metadata"} {
		t.Run(stage, func(t *testing.T) {
			f := newFixture(t)
			s := f.store
			w := f.closedOutput()
			dir := s.itemDir(w.id)
			mustMkdir(t, dir)
			item := Item{ID: w.id, OperationID: w.id, SessionKey: f.ledger().Key, Provider: prov, SessionID: sid, OriginalPath: w.Dir, Via: "operation", Kind: "dir", TrashedAt: s.now(), RestoreOnly: stage != "metadata"}
			if err := writeItem(dir, item); err != nil {
				t.Fatal(err)
			}
			if stage != "intent" {
				if err := os.Rename(w.Dir, filepath.Join(dir, itemData)); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			if f.ledger().Operations[0].State != "moved" {
				t.Fatal("missing recovery")
			}
			requirePayload(t, filepath.Join(dir, itemData))
			items, err := s.Items()
			if err != nil || len(items) != 1 || items[0].RestoreOnly {
				t.Fatalf("%v %v", items, err)
			}
		})
	}
}

func TestStorageReconcileCursor(t *testing.T) {
	f := newFixture(t)
	s := f.store
	for i := 0; i < 129; i++ {
		if _, _, err := s.Begin(prov, fmt.Sprint(i), f.repo, f.repo); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Reconcile(t.Context()); err != nil || !s.ReconcilePending() {
		t.Fatalf("missing continuation %v", err)
	}
	if err := s.Reconcile(t.Context()); err != nil || s.ReconcilePending() {
		t.Fatalf("cursor did not clear %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(s.Reconcile(ctx), context.Canceled) {
		t.Fatal("ignored cancellation")
	}
}

func TestStorageReplacedRootStaysPut(t *testing.T) {
	f := newFixture(t)
	dir := f.ledger().ScratchDir
	if err := os.Rename(dir, dir+"-old"); err != nil {
		t.Fatal(err)
	}
	mustMkdir(t, dir)
	mustWrite(t, filepath.Join(dir, "payload"), "saved")
	res, err := f.store.Collect(prov, sid)
	if err != nil || len(res.Trashed) != 0 || f.ledger().Collected != nil {
		t.Fatalf("replacement collected: %+v %v", res, err)
	}
	requirePayload(t, dir)
}

func TestStorageRestoreAndPurgeCannotOverlap(t *testing.T) {
	f := newFixture(t)
	s := f.store
	w := f.closedOutput()
	if err := s.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.withItemLock(w.id, func() error {
		if _, err := s.Restore(w.id); !errors.Is(err, errBusy) {
			t.Fatalf("restore ignored lock: %v", err)
		}
		if _, err := s.Empty(EmptyFilter{IDs: []string{w.id}}); !errors.Is(err, errBusy) {
			t.Fatalf("empty ignored lock: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Restore(w.id); err != nil {
		t.Fatal(err)
	}
	requirePayload(t, w.Dir)
}

func TestStorageChangedSessionProtectsSiblingOutput(t *testing.T) {
	f := newFixture(t)
	closed := f.closedOutput()
	dir := f.ledger().ScratchDir
	if err := os.Rename(dir, dir+"-previous"); err != nil {
		t.Fatal(err)
	}
	mustMkdir(t, dir)
	if err := f.store.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	requirePayload(t, closed.Dir)
	if f.ledger().Operations[0].State != "protected" {
		t.Fatal("lost session identity did not suspend collection")
	}
}
