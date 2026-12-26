//go:build darwin || linux

package storage

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Stage the durable states left by process termination without changing
// production timing or injecting filesystem failures into other tests.
func interruptedRestore(t *testing.T, f *fixture, moved bool) Item {
	t.Helper()
	s := f.store
	sc := f.ledger().ScratchDir
	mustWrite(t, filepath.Join(sc, "payload"), "saved")
	result, err := s.Collect(prov, sid)
	if err != nil || len(result.Trashed) != 1 {
		t.Fatalf("collect: %+v %v", result, err)
	}
	item := result.Trashed[0]
	dir := s.itemDir(item.ID)
	data := filepath.Join(dir, itemData)
	id, err := lstatIdent(data)
	if err != nil {
		t.Fatal(err)
	}
	intent := operationEntry(sc, id, s.now())
	item.RestoreIntent, item.RestoreOnly = &intent, true
	if err := writeItem(dir, item); err != nil {
		t.Fatal(err)
	}
	if err := s.restorePass(&item, false); err != nil {
		t.Fatal(err)
	}
	if !f.ledger().ScratchRestored {
		t.Fatal("restore not protected before rename")
	}
	if moved {
		if err := moveExact(data, &id, filepath.Dir(sc), filepath.Base(sc)); err != nil {
			t.Fatal(err)
		}
	}
	return item
}

func TestRestoreRecoversBeforeAndAfterRename(t *testing.T) {
	for _, moved := range []bool{false, true} {
		name := "before rename"
		if moved {
			name = "after rename before final commit"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			s := f.store
			item := interruptedRestore(t, f, moved)
			if res, err := s.Empty(EmptyFilter{All: true}); err != nil || len(res.Removed) != 0 {
				t.Fatalf("empty: %+v %v", res, err)
			}
			if res, err := s.Collect(prov, sid); err != nil || len(res.Trashed) != 0 {
				t.Fatalf("delayed collection: %+v %v", res, err)
			}
			f.expireTrash()
			if _, err := s.readItem(item.ID); err != nil {
				t.Fatalf("purge removed recovery record: %v", err)
			}
			if err := s.SaveConfig(Config{RetentionDays: 7}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := s.Reconcile(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := os.Lstat(s.itemDir(item.ID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("retained completed item: %v", err)
			}
			if res, err := s.Collect(prov, sid); err != nil || len(res.Trashed) != 0 {
				t.Fatalf("post-recovery collection: %+v %v", res, err)
			}
			requirePayload(t, item.OriginalPath)
		})
	}
}

func TestRestoreRecoveryRefusesAmbiguousPaths(t *testing.T) {
	for _, state := range []string{"both present", "neither present", "changed destination", "changed source"} {
		t.Run(state, func(t *testing.T) {
			f := newFixture(t)
			s := f.store
			item := interruptedRestore(t, f, false)
			data := filepath.Join(s.itemDir(item.ID), itemData)
			if state != "both present" {
				if err := os.Rename(data, data+".kept"); err != nil {
					t.Fatal(err)
				}
				requirePayload(t, data+".kept")
			}
			if state == "both present" || state == "changed destination" {
				mustWrite(t, item.OriginalPath, "replacement")
			}
			if state == "changed source" {
				mustMkdir(t, data)
			}
			if err := s.recoverRestores(t.Context()); err == nil {
				t.Fatal("ambiguous state finalized")
			}
			if got, err := s.readItem(item.ID); err != nil || !got.RestoreOnly || got.RestoreIntent == nil {
				t.Fatalf("missing restore evidence: %+v %v", got, err)
			}
			if state == "both present" || state == "changed destination" {
				if buf, err := os.ReadFile(item.OriginalPath); err != nil || string(buf) != "replacement" {
					t.Fatalf("replacement changed: %q %v", buf, err)
				}
			}
		})
	}
}

func TestOperationRestoreInterruptedCommit(t *testing.T) {
	f := newFixture(t)
	s := f.store
	w, err := s.StartOperation(prov, sid)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(w.Dir, "payload"), "saved")
	if err := w.Close([]string{"payload"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	op := f.ledger().Operations[0]
	item, err := s.readItem(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	item.RestoreOnly, item.RestoreIntent = true, &op.Root
	if err := writeItem(s.itemDir(item.ID), item); err != nil {
		t.Fatal(err)
	}
	if err := s.restorePass(&item, false); err != nil {
		t.Fatal(err)
	}
	if got := f.ledger().Operations[0].State; got != "restoring" {
		t.Fatalf("before rename: %s", got)
	}
	if err := s.restoreData(&item); err != nil {
		t.Fatal(err)
	}
	if err := s.releaseOperation(prov, sid, op.ID); err != nil {
		t.Fatal(err)
	}
	requirePayload(t, w.Dir)
	if err := s.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.ledger().Operations[0].State; got != "restored" {
		t.Fatalf("after recovery: %s", got)
	}
	if err := s.releaseOperation(prov, sid, op.ID); err != nil {
		t.Fatal(err)
	}
	requirePayload(t, w.Dir)
}

func TestRestoreRebuildsMissingLedger(t *testing.T) {
	f := newFixture(t)
	s := f.store
	path := filepath.Join(f.tmp, "saved")
	f.run(shell("create", "touch "+path), func() { mustWrite(t, path, "saved") }, "")
	result, err := s.Collect(prov, sid)
	if err != nil || len(result.Trashed) != 1 {
		t.Fatalf("collect: %+v %v", result, err)
	}
	if err := os.Remove(s.ledgerPath(f.ledger().Key)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Restore(result.Trashed[0].ID); err != nil {
		t.Fatal(err)
	}
	if entries := f.entries(); len(entries) != 1 || entries[0].Path != path || entries[0].Left != leftRestored {
		t.Fatalf("missing protection: %+v", entries)
	}
	if res, err := s.Collect(prov, sid); err != nil || len(res.Trashed) != 0 {
		t.Fatalf("recollected: %+v %v", res, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "saved" {
		t.Fatalf("restored: %q %v", got, err)
	}
}
