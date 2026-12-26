//go:build darwin || linux

package storage

import (
	"os"
	"path/filepath"
	"testing"
)

func (f *fixture) startWriter() *Writer {
	f.t.Helper()
	id, err := lstatIdent(f.ledger().ScratchDir)
	if err != nil {
		f.t.Fatal(err)
	}
	if id.Generation == "" {
		f.t.Skip("filesystem lacks persistent identity")
	}
	w, err := f.store.StartOperation(prov, sid)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = w.Cancel() })
	return w
}

func TestStorageIndependentOperationWriters(t *testing.T) {
	f := newFixture(t)
	before := f.ledger()
	first, second := f.startWriter(), f.startWriter()
	if first.Dir == second.Dir || strictlyWithin(first.Dir, before.ScratchDir) {
		t.Fatal("shared staging")
	}
	mustWrite(t, filepath.Join(first.Dir, "payload"), "saved")
	if err := first.Close([]string{"payload"}); err != nil {
		t.Fatal(err)
	}
	after := f.ledger()
	if !after.LastSeen.Equal(before.LastSeen) || len(after.Operations) != 2 || after.Operations[0].State != "closed" || after.Operations[1].State != "writing" {
		t.Fatalf("ledger = %+v", after)
	}
	op := after.Operations[0]
	if err := op.verify(first.Dir); err != nil {
		t.Fatal(err)
	}
	lock := f.store.operationLock(second.id)
	if ok, err := lock.TryLock(); err != nil || ok {
		t.Fatalf("competing lock = %v, err = %v", ok, err)
	}
	if err := second.Cancel(); err != nil {
		t.Fatal(err)
	}
	if f.ledger().Operations[1].State != "cancelled" {
		t.Fatal("cancellation missing")
	}
	if ok, err := lock.TryLock(); err != nil || !ok {
		t.Fatalf("lock after cancellation = %v, err = %v", ok, err)
	}
	defer lock.Unlock()
	requirePayload(t, first.Dir)
	mustWrite(t, filepath.Join(first.Dir, "payload"), "later write")
	if op.verify(first.Dir) == nil {
		t.Fatal("modified output accepted")
	}
}

func TestStorageOperationRejectsUnverifiedContents(t *testing.T) {
	for _, kind := range []string{"missing", "extra", "symlink", "hardlink", "directory", "duplicate", "replacement", "traversal"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			w := f.startWriter()
			path := filepath.Join(w.Dir, "payload")
			outside := filepath.Join(f.tmp, "other")
			mustWrite(t, outside, "outside")
			expected := []string{"payload"}
			switch kind {
			case "missing":
			case "extra":
				mustWrite(t, path, "saved")
				mustWrite(t, filepath.Join(w.Dir, "extra"), "extra")
			case "symlink":
				if err := os.Symlink(outside, path); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(outside, path); err != nil {
					t.Fatal(err)
				}
			case "directory":
				mustMkdir(t, path)
			case "duplicate":
				mustWrite(t, path, "saved")
				mustWrite(t, filepath.Join(w.Dir, "second"), "saved")
				expected = append(expected, "payload")
			case "replacement":
				if err := os.Rename(w.Dir, w.Dir+"-old"); err != nil {
					t.Fatal(err)
				}
				mustMkdir(t, w.Dir)
				mustWrite(t, path, "saved")
			case "traversal":
				mustWrite(t, path, "saved")
				expected = []string{"../payload"}
			}
			if err := w.Close(expected); err == nil {
				t.Fatal("unverified operation closed")
			}
			if op := f.ledger().Operations[0]; op.State != "partial" || len(op.Outputs) != 0 {
				t.Fatalf("operation = %+v", op)
			}
			if got, err := os.ReadFile(outside); err != nil || string(got) != "outside" {
				t.Fatalf("outside = %q, err = %v", got, err)
			}
		})
	}
}
