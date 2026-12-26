//go:build darwin || linux

package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestStorageInventoryBaseline(t *testing.T) {
	for _, count := range []int{0, 83, 1000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			root := t.TempDir()
			st := Open(filepath.Join(root, "home"))
			st.ScratchBase = filepath.Join(root, "scratch")
			mustMkdir(t, st.ScratchBase)
			for i := 0; i < count; i++ {
				key := fmt.Sprintf("%012x", i)
				dir := filepath.Join(st.ScratchBase, key)
				mustMkdir(t, dir)
				mustWrite(t, filepath.Join(dir, "result"), "abc")
			}
			started := time.Now()
			status, err := st.Status()
			if err != nil {
				t.Fatal(err)
			}
			b, err := json.Marshal(status)
			if err != nil {
				t.Fatal(err)
			}
			elapsed := time.Since(started)
			var wire Status
			if err = json.Unmarshal(b, &wire); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			total := sizeOf(st.ScratchBase)
			t.Logf("status=%v scan=%v ledger=%d logical=%d", elapsed, time.Since(start), wire.LiveBytes, total)
			if total != int64(3*count) || wire.LiveBytes != total || wire.UnknownCount != count || wire.UnknownBytes != total || wire.Incomplete {
				t.Fatalf("unexpected inventory: %d %d", total, wire.LiveBytes)
			}
		})
	}
}

func TestStorageSizeBound(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a")
	mustWrite(t, a, "abc")
	if err := os.Link(a, filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}
	if sizeOfBounded(dir, 2) != 3 || sizeOf(dir) != 6 {
		t.Fatal("walk should stop at the entry budget and count logical bytes per path")
	}
}

func TestStorageCrossVolumeRefusesCopy(t *testing.T) {
	f := newFixture(t)
	sc := f.ledger().ScratchDir
	mustWrite(t, filepath.Join(sc, "payload"), "saved")
	id, err := lstatIdent(sc)
	if err != nil {
		t.Fatal(err)
	}
	err = moveWithRename(sc, &id, f.tmp, itemData, func(int, string, int, string) error { return syscall.EXDEV })
	if !errors.Is(err, errOtherVolume) {
		t.Fatalf("wrong rename result %v", err)
	}
	requirePayload(t, sc)
	if _, err = os.Lstat(filepath.Join(f.tmp, itemData)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("destination changed: %v", err)
	}
}

func TestStorageInventoryOwnershipAndBudget(t *testing.T) {
	f := newFixture(t)
	s := f.store
	dir := f.ledger().ScratchDir
	now := f.ledger().LastSeen.Add(25 * time.Hour)
	s.Now = func() time.Time { return now }
	path := filepath.Join(dir, "note")
	mustWrite(t, path, "abc")
	if err := os.Link(path, filepath.Join(dir, "second")); err != nil {
		t.Fatal(err)
	}
	foreign := t.TempDir()
	mustWrite(t, filepath.Join(foreign, "private"), "outside")
	if err := os.Symlink(foreign, filepath.Join(dir, "external")); err != nil {
		t.Fatal(err)
	}
	st, err := s.Status()
	if err != nil || len(st.Sessions) != 1 || st.LiveBytes != 3 || st.ProtectedBytes != 3 || !st.Sessions[0].Reviewable || st.Sessions[0].Activity != "quiet" {
		t.Fatalf("%+v %v", st, err)
	}
	if err := os.Rename(dir, filepath.Join(foreign, "old")); err != nil {
		t.Fatal(err)
	}
	mustMkdir(t, dir)
	mustWrite(t, filepath.Join(dir, "other"), "12345")
	st, err = s.Status()
	if err != nil || st.UnknownBytes != 5 || st.Sessions[0].Reviewable || st.Sessions[0].ScratchBytes != 0 {
		t.Fatalf("%+v %v", st, err)
	}
	scan := inventory{status: &st, remaining: 1}
	if scan.measure(dir) != 0 || !st.Incomplete {
		t.Fatal("bounded scan must signal partial results")
	}
}
