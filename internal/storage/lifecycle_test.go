//go:build darwin || linux

package storage

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func (f *fixture) ledger() *Session {
	f.t.Helper()
	sess, err := f.store.Session(prov, sid)
	if err != nil || sess == nil {
		f.t.Fatalf("session = %+v, err = %v", sess, err)
	}
	return sess
}

func (f *fixture) expireTrash() {
	f.t.Helper()
	after := f.store.now().Add((DefaultRetentionDays + 1) * 24 * time.Hour)
	f.store.Now = func() time.Time { return after }
	if _, err := f.store.Purge(); err != nil {
		f.t.Fatal(err)
	}
}

func requirePayload(t *testing.T, dir string) {
	t.Helper()
	if got, err := os.ReadFile(filepath.Join(dir, "payload")); err != nil || string(got) != "saved" {
		t.Fatalf("payload = %q, err = %v", got, err)
	}
}

// A failed move must preserve both the original payload and its owner.
func TestStorageFailedScratchRenameThenPurge(t *testing.T) {
	f := newFixture(t)
	s := f.store
	sc := f.ledger().ScratchDir
	mustWrite(t, filepath.Join(sc, "payload"), "saved")
	// A rename into a descendant fails even when the test runs as root.
	// Keep the session ledger separate by linking only its trash directory.
	if err := os.Symlink(sc, s.trashDir()); err != nil {
		t.Fatal(err)
	}
	now := f.ledger().StartedAt.Add(time.Hour)
	s.Now = func() time.Time { return now }
	res, err := s.Collect(prov, sid)
	if err != nil || len(res.Trashed) != 0 || len(res.Left) != 1 {
		t.Fatalf("collect = %+v, err = %v", res, err)
	}
	ended := f.ledger()
	if ended.EndedAt == nil || !ended.EndedAt.Equal(now) || ended.Collected != nil || ended.CollectionError == "" || ended.LastSeen.Equal(now) {
		t.Fatalf("failed move ledger = %+v", ended)
	}
	requirePayload(t, sc)
	if err := os.Remove(s.trashDir()); err != nil {
		t.Fatal(err)
	}
	f.expireTrash()
	requirePayload(t, sc)
	if _, err := os.Stat(s.ledgerPath(ended.Key)); err != nil {
		t.Fatalf("missing unresolved ledger, stat = %v", err)
	}
}

func TestStorageMissingEndPreservesScratch(t *testing.T) {
	f := newFixture(t)
	before := f.ledger()
	mustWrite(t, filepath.Join(before.ScratchDir, "payload"), "saved")
	f.expireTrash()
	after := f.ledger()
	if after.EndedAt != nil || after.Collected != nil || !after.LastSeen.Equal(before.LastSeen) {
		t.Fatalf("unexpected ledger = %+v", after)
	}
	requirePayload(t, after.ScratchDir)
}

func TestStorageLateCollectAfterResume(t *testing.T) {
	f := newFixture(t)
	s := f.store
	if _, err := s.Collect(prov, sid); err != nil {
		t.Fatal(err)
	}
	end := f.ledger().EndedAt
	if end == nil {
		t.Fatal("missing end")
	}
	resume := end.Add(time.Hour)
	s.Now = func() time.Time { return resume }
	sc, _, err := s.Begin(prov, sid, f.repo, f.repo)
	if err != nil {
		t.Fatal(err)
	}
	if sess := f.ledger(); sess.EndedAt != nil || !sess.LastSeen.Equal(resume) {
		t.Fatalf("resumed ledger = %+v", sess)
	}
	mustWrite(t, filepath.Join(sc, "payload"), "saved")
	// A delayed collector has only the same provider and session ID.
	res, err := s.Collect(prov, sid)
	if err != nil || len(res.Trashed) != 0 || f.ledger().EndedAt != nil {
		t.Fatalf("late collect = %+v, err = %v", res, err)
	}
	requirePayload(t, sc)
}

func TestStorageRestoredScratchAfterRetention(t *testing.T) {
	f := newFixture(t)
	s := f.store
	sc := f.ledger().ScratchDir
	mustWrite(t, filepath.Join(sc, "payload"), "saved")
	res, err := s.Collect(prov, sid)
	if err != nil || len(res.Trashed) != 1 {
		t.Fatalf("collect = %+v, err = %v", res, err)
	}
	if _, err := s.Restore(res.Trashed[0].ID); err != nil {
		t.Fatal(err)
	}
	if !f.ledger().ScratchRestored {
		t.Fatal("missing restoration marker")
	}
	if res, err := s.Collect(prov, sid); err != nil || len(res.Trashed) != 0 {
		t.Fatalf("restored collect = %+v, err = %v", res, err)
	}
	f.expireTrash()
	requirePayload(t, sc)
	if sess, err := s.Session(prov, sid); err != nil || sess == nil || !sess.ScratchRestored {
		t.Fatalf("missing restoration marker, session = %+v, err = %v", sess, err)
	}
}

func TestStorageInterruptedScratchFinalization(t *testing.T) {
	f := newFixture(t)
	s := f.store
	sess := f.ledger()
	sc := sess.ScratchDir
	mustWrite(t, filepath.Join(sc, "payload"), "saved")
	now := s.now()
	item := Item{ID: newID(now), OriginalPath: sc, Kind: "dir", Via: ViaScratch, Provider: prov, SessionID: sid, SessionKey: sess.Key, TrashedAt: now, RestoreOnly: true}
	dir := s.itemDir(item.ID)
	mustMkdir(t, dir)
	if err := writeItem(dir, item); err != nil {
		t.Fatal(err)
	}
	id, err := lstatIdent(sc)
	if err != nil {
		t.Fatal(err)
	}
	if err := moveExact(sc, &id, dir, itemData); err != nil {
		t.Fatal(err)
	}
	// Stop between the move and the final metadata write.
	f.expireTrash()
	items, err := s.Items()
	if err != nil || len(items) != 1 || !items[0].RestoreOnly || items[0].PurgeAt != nil {
		t.Fatalf("items = %+v, err = %v", items, err)
	}
	requirePayload(t, filepath.Join(dir, itemData))
	if _, err := s.Restore(item.ID); err != nil {
		t.Fatal(err)
	}
	if !f.ledger().ScratchRestored {
		t.Fatal("missing restoration marker")
	}
	requirePayload(t, sc)
}

func TestStorageCrossVolumeScratch(t *testing.T) {
	f := newFixture(t)
	s := f.store
	other, err := os.MkdirTemp("/dev/shm", "openbox-storage-test-")
	if err != nil {
		t.Skip("no second temporary filesystem")
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(other); err != nil {
			t.Error(err)
		}
	})
	dest, err := lstatIdent(other)
	if err != nil {
		t.Fatal(err)
	}
	sc := f.ledger().ScratchDir
	id, err := lstatIdent(sc)
	if err != nil {
		t.Fatal(err)
	}
	if id.Dev == dest.Dev {
		t.Skip("temporary directories share a volume")
	}
	mustWrite(t, filepath.Join(sc, "payload"), "saved")
	if err := moveExact(sc, &id, other, itemData); !errors.Is(err, errOtherVolume) {
		t.Fatalf("cross-volume rename = %v", err)
	}
	requirePayload(t, sc)
	if err := os.Symlink(other, s.trashDir()); err != nil {
		t.Fatal(err)
	}
	res, err := s.Collect(prov, sid)
	if err != nil || len(res.Trashed) != 0 || f.ledger().EndedAt == nil {
		t.Fatalf("cross-volume collect = %+v, err = %v", res, err)
	}
	requirePayload(t, sc)
}

func TestStorageRestoreLedgerBusy(t *testing.T) {
	f := newFixture(t)
	s := f.store
	sc := f.ledger().ScratchDir
	mustWrite(t, filepath.Join(sc, "payload"), "saved")
	result, err := s.Collect(prov, sid)
	if err != nil || len(result.Trashed) != 1 {
		t.Fatalf("collect: %+v %v", result, err)
	}
	s.LockWait = time.Millisecond
	err = s.update(prov, sid, false, func(locked *Session) error {
		if _, err := s.Restore(result.Trashed[0].ID); err == nil {
			t.Fatal("restore succeeded despite locked ledger")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(sc); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("renamed before ledger commit: %v", err)
	}
	items, err := s.Items()
	if err != nil || len(items) != 1 || items[0].RestoreIntent == nil || !items[0].RestoreOnly {
		t.Fatalf("remaining metadata: %v %v", items, err)
	}
	requirePayload(t, filepath.Join(s.itemDir(items[0].ID), itemData))
	s.LockWait = 0
	if err := s.recoverRestores(t.Context()); err != nil {
		t.Fatal(err)
	}
	requirePayload(t, sc)
	if !f.ledger().ScratchRestored {
		t.Fatal("missing protection after retry")
	}
}
