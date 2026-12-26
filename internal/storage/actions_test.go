//go:build darwin || linux

package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStorageActionConfirmation(t *testing.T) {
	f := newFixture(t)
	key := f.ledger().Key
	now := time.Now()
	f.store.Now = func() time.Time { return now }
	p, err := f.store.Action("finish", key, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][3]string{{"finish", key, strings.Repeat("a", 64)}, {"keep", key, p.Token}, {"finish", "../", p.Token}} {
		if _, err := f.store.Action(tc[0], tc[1], tc[2]); err == nil {
			t.Fatal("unbound action")
		}
	}
	now = now.Add(5 * time.Minute)
	if _, err = f.store.Action("finish", key, p.Token); err == nil {
		t.Fatal("expired")
	}
	p, err = f.store.Action("finish", key, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.store.Begin(prov, sid, f.repo, f.repo); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.Action("finish", key, p.Token); err == nil {
		t.Fatal("resumed generation")
	}
	before := f.ledger()
	for _, action := range []string{"finish", "keep"} {
		p, err = f.store.Action(action, key, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.store.Action(action, key, p.Token); err != nil {
			t.Fatal(err)
		}
		if _, err = f.store.Action(action, key, p.Token); err == nil {
			t.Fatal("replay")
		}
	}
	after := f.ledger()
	if !after.Finished || !after.Keep || after.EndedAt != nil || !after.LastSeen.Equal(before.LastSeen) {
		t.Fatal("intent changed run")
	}
}

func TestStorageActionReleaseAndRecovery(t *testing.T) {
	for _, action := range []string{"restore", "empty"} {
		t.Run(action, func(t *testing.T) {
			f := newFixture(t)
			key := f.ledger().Key
			w, active := f.startWriter(), f.startWriter()
			note := filepath.Join(f.ledger().ScratchDir, "unclassified")
			mustWrite(t, note, "keep")
			mustWrite(t, filepath.Join(w.Dir, "file"), "saved")
			if err := w.Close([]string{"file"}); err != nil {
				t.Fatal(err)
			}
			p, err := f.store.Action("release", key, "")
			if err != nil || len(p.Paths) != 1 || p.Paths[0] != w.Dir || p.Bytes != 5 || !contains(p.Excluded, active.Dir) {
				t.Fatalf("%+v %v", p, err)
			}
			if _, err = f.store.Action("release", key, p.Token); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{note, active.Dir} {
				if _, err = os.Stat(path); err != nil {
					t.Fatal(err)
				}
			}
			p, err = f.store.Action(action, w.id, "")
			if err != nil || p.Bytes != 5 {
				t.Fatalf("%+v %v", p, err)
			}
			if _, err = f.store.Action(action, w.id, p.Token); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(w.Dir); (action == "restore") != (err == nil) {
				t.Fatalf("%s %v", action, err)
			}
			if _, err = os.Stat(f.store.itemDir(w.id)); !os.IsNotExist(err) {
				t.Fatal("trash survived")
			}
		})
	}
}

func TestStorageActionChangedAndBusy(t *testing.T) {
	f := newFixture(t)
	key := f.ledger().Key
	w := f.startWriter()
	file := filepath.Join(w.Dir, "file")
	mustWrite(t, file, "saved")
	if err := w.Close([]string{"file"}); err != nil {
		t.Fatal(err)
	}
	l := f.store.operationLock(w.id)
	if ok, err := l.TryLock(); err != nil || !ok {
		t.Fatal(err)
	}
	if err := f.store.releaseOperation(prov, sid, w.id); err != nil {
		t.Fatal(err)
	}
	p, err := f.store.Action("retry", key, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.Action("retry", key, p.Token); err == nil {
		t.Fatal("busy")
	}
	if err = l.Unlock(); err != nil {
		t.Fatal(err)
	}
	p, err = f.store.Action("retry", key, "")
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, file, "changed")
	if _, err = f.store.Action("retry", key, p.Token); err == nil {
		t.Fatal("changed")
	}
	if _, err = os.Stat(file); err != nil {
		t.Fatal(err)
	}
}

func TestStorageActionEmptyRejectsChangedDescendant(t *testing.T) {
	f := newFixture(t)
	note := filepath.Join(f.ledger().ScratchDir, "unclassified")
	mustWrite(t, note, "saved")
	res, err := f.store.Collect(prov, sid)
	if err != nil || len(res.Trashed) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	id := res.Trashed[0].ID
	p, err := f.store.Action("empty", id, "")
	if err != nil {
		t.Fatal(err)
	}
	changed := filepath.Join(f.store.itemDir(id), itemData, "unclassified")
	mustWrite(t, changed, "new work")
	if _, err = f.store.Action("empty", id, p.Token); err == nil {
		t.Fatal("stale empty")
	}
	if b, err := os.ReadFile(changed); err != nil || string(b) != "new work" {
		t.Fatal("lost changes")
	}
}
