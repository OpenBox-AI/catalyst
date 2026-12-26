//go:build windows || darwin || linux

package storage

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Use the platform's real private directories, ownership and no-replace
// rename. Never run this against an installed home or a live scratch base.
func TestStorageManagedLifecycle(t *testing.T) {
	root := t.TempDir()
	s := Open(filepath.Join(root, "home"))
	s.ScratchBase = filepath.Join(root, "scratch")
	const provider, session = "codex", "managed-recovery"
	sc, _, err := s.Begin(provider, session, root+"-repo", "")
	if err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(sc, "note")
	content := []byte("resumable")
	if err = os.WriteFile(note, content, 0600); err != nil {
		t.Fatal(err)
	}
	writer, err := s.StartOperation(provider, session)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(writer.Dir, "output")
	if err = os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(30 * 24 * time.Hour)
	s.Now = func() time.Time { return now }
	if err = s.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Purge(); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close([]string{"output"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	items, err := s.Items()
	if err != nil || len(items) != 1 || items[0].RestoreOnly {
		t.Fatalf("items=%v err=%v", items, err)
	}
	if _, err = s.Restore(items[0].ID); err != nil {
		t.Fatal(err)
	}
	if err = s.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{note, path} {
		data, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(data, content) {
			t.Fatalf("lost file %v", err)
		}
	}
}

func TestStoragePurgeSkipsKeptOperation(t *testing.T) {
	root := t.TempDir()
	s := Open(filepath.Join(root, "home"))
	s.ScratchBase = filepath.Join(root, "scratch")
	cfg := DefaultConfig()
	cfg.RetentionDays = 2
	if err := s.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s.Now = func() time.Time { return now }
	const provider = "codex"
	for _, session := range []string{"kept", "expired"} {
		if _, _, err := s.Begin(provider, session, root+"-repo", ""); err != nil {
			t.Fatal(err)
		}
		w, err := s.StartOperation(provider, session)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(w.Dir, "output"), []byte(session), 0600); err != nil {
			t.Fatal(err)
		}
		if err := w.Close([]string{"output"}); err != nil {
			t.Fatal(err)
		}
		if err := s.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Hour)
	}
	items, err := s.Items()
	if err != nil || len(items) != 2 || items[0].SessionID != "kept" || items[1].SessionID != "expired" || items[1].Bytes == 0 {
		t.Fatalf("items=%v err=%v", items, err)
	}
	kept := items[0]
	preview, err := s.Action("keep", kept.SessionKey, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Action("keep", kept.SessionKey, preview.Token); err != nil {
		t.Fatal(err)
	}
	now = now.Add(72 * time.Hour)
	for i, wantBytes := range []int64{items[1].Bytes, 0} {
		rec, err := s.Purge()
		if err != nil || rec.Error != "" || rec.Removed != 1-i || rec.Bytes != wantBytes {
			t.Fatalf("purge %d: %+v err=%v", i+1, rec, err)
		}
	}
	if _, err := s.Empty(EmptyFilter{IDs: []string{kept.ID}}); err != errChanged {
		t.Fatalf("empty kept item: %v", err)
	}
	items, err = s.Items()
	if err != nil || len(items) != 1 || items[0].ID != kept.ID {
		t.Fatalf("remaining items=%v err=%v", items, err)
	}
	data, err := os.ReadFile(filepath.Join(s.itemDir(kept.ID), itemData, "output"))
	if err != nil || string(data) != "kept" {
		t.Fatalf("kept output=%q err=%v", data, err)
	}
}

func TestStorageActivityOnly(t *testing.T) {
	ordinary := Session{Version: ledgerVersion, Generation: 1, ScratchIdentity: &Entry{Via: ViaScratch}}
	if !ordinary.activityOnly() {
		t.Fatal("ordinary session start requires a full sync")
	}
	now := time.Now()
	for name, sess := range map[string]Session{
		"migration":         {Version: "1"},
		"operation":         {Version: ledgerVersion, Operations: []Operation{{ID: "output"}}},
		"attributed":        {Version: ledgerVersion, Entries: []Entry{{Path: "output"}}},
		"pending":           {Version: ledgerVersion, Pending: []Pending{{ToolUseID: "write"}}},
		"kept":              {Version: ledgerVersion, Keep: true},
		"finished":          {Version: ledgerVersion, Finished: true},
		"restored":          {Version: ledgerVersion, ScratchRestored: true},
		"collected":         {Version: ledgerVersion, Collected: &now},
		"ended":             {Version: ledgerVersion, EndedAt: &now},
		"collection failed": {Version: ledgerVersion, CollectionError: "busy"},
	} {
		if sess.activityOnly() {
			t.Errorf("%s ledger eligible for lighter sync", name)
		}
	}
}

func TestStorageAtomicWritePreservesFileOnSyncFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.json")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	err := writeFileAtomicWithSync(path, []byte("replacement"), func(*os.File) error {
		return os.ErrPermission
	})
	if err != os.ErrPermission {
		t.Fatalf("sync error = %v, want permission denied", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
		t.Fatalf("previous file = %q err=%v", data, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected files after sync failure: %v err=%v", entries, err)
	}
}

func TestStorageManagedRestoreAfterRename(t *testing.T) {
	root := t.TempDir()
	openStore := func() *Store {
		s := Open(filepath.Join(root, "home"))
		s.ScratchBase = filepath.Join(root, "scratch")
		return s
	}
	s := openStore()
	const provider, session = "codex", "interrupted-restore"
	if _, _, err := s.Begin(provider, session, root+"-repo", ""); err != nil {
		t.Fatal(err)
	}
	w, err := s.StartOperation(provider, session)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(w.Dir, "output")
	if err := os.WriteFile(path, []byte("saved"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := w.Close([]string{"output"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	item, err := s.readItem(w.id)
	if err != nil {
		t.Fatal(err)
	}
	id, err := lstatIdent(filepath.Join(s.itemDir(w.id), itemData))
	if err != nil {
		t.Fatal(err)
	}
	intent := operationEntry(item.OriginalPath, id, s.now())
	item.RestoreOnly, item.RestoreIntent = true, &intent
	if err := writeItem(s.itemDir(w.id), item); err != nil {
		t.Fatal(err)
	}
	if err := s.restorePass(&item, false); err != nil {
		t.Fatal(err)
	}
	if err := s.restoreData(&item); err != nil {
		t.Fatal(err)
	}

	// Restart after the rename, before the final ledger commit.
	s = openStore()
	assertState := func(want string) {
		t.Helper()
		sess, err := s.read(Key(provider, session))
		if err != nil {
			t.Fatal(err)
		}
		if len(sess.Operations) != 1 || sess.Operations[0].ID != w.id || sess.Operations[0].State != want {
			t.Fatalf("want %s operation, got %+v", want, sess.Operations)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != "saved" {
			t.Fatalf("output=%q err=%v", data, err)
		}
	}
	assertState("restoring")
	for range 2 {
		if err := s.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		assertState("restored")
		if items, err := s.Items(); err != nil || len(items) != 0 {
			t.Fatalf("unexpected trash after recovery: %v err=%v", items, err)
		}
	}
}
