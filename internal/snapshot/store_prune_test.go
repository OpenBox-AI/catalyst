package snapshot

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// bigFile writes a file of incompressible bytes, so each snapshot adds real
// object data.
func bigFile(t *testing.T, work, rel string, n int) {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	write(t, work, rel, string(b))
}

// Over the store cap, a prune frees bytes from the oldest snapshots until the
// store fits, measuring after the gc that frees them, and it never removes the
// snapshot just taken. Before, every snapshot went, the newest included,
// because the size was measured before any bytes were freed.
func TestPruneByTheStoreCapKeepsTheNewestAndStopsWhenTheStoreFits(t *testing.T) {
	work, home := repo(t)
	var snaps []Snapshot
	for i := 0; i < 5; i++ {
		bigFile(t, work, "big.bin", 300<<10) // a new blob each time, so each snapshot owns its bytes
		_ = i
		s, err := Take(context.Background(), opts(home), work)
		if err != nil {
			t.Fatal(err)
		}
		snaps = append(snaps, s)
	}
	full := StoreSize(home)
	prev := storeCap
	storeCap = full * 6 / 10
	t.Cleanup(func() { storeCap = prev })

	newest := snaps[len(snaps)-1]
	removed, err := Prune(context.Background(), home, time.Now(), newest.ID)
	if err != nil {
		t.Fatal(err)
	}
	left, _ := List(home)
	if removed == 0 || removed >= len(snaps) || len(left) != len(snaps)-removed {
		t.Fatalf("removed %d of %d snapshots, %d left", removed, len(snaps), len(left))
	}
	found := false
	for _, s := range left {
		found = found || s.ID == newest.ID
	}
	if !found {
		t.Fatal("the snapshot just taken was pruned")
	}
	if got := StoreSize(home); got > storeCap+(100<<10) {
		t.Fatalf("the store is %d bytes after the prune, cap %d", got, storeCap)
	}
	// What is kept restores: the newest snapshot's objects survived the gc.
	if _, err := Find(home, newest.ID); err != nil {
		t.Fatal(err)
	}
}

// The snapshot being taken survives a retention prune even when it is
// older than the retention (a clock that stepped back).
func TestPruneNeverRemovesTheNamedSnapshot(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "changed\n")
	s, err := Take(context.Background(), opts(home), work)
	if err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(Retention + time.Hour)
	if n, _ := Prune(context.Background(), home, later, s.ID); n != 0 {
		t.Fatalf("pruned the named snapshot (%d)", n)
	}
	if n, _ := Prune(context.Background(), home, later, ""); n != 1 {
		t.Fatalf("an expired snapshot was not pruned (%d)", n)
	}
}

// A snapshot that finds another one running for the same work tree is not
// taken, and that starts no cooldown: the next one, once the other is done,
// is taken at once. Before, the wait timed out as ErrTimeout and the
// work tree was refused for ten minutes.
func TestLockContentionStartsNoCooldown(t *testing.T) {
	work, home := repo(t)
	write(t, work, "a.txt", "changed\n")
	r, err := inspect(context.Background(), work)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := lock(home, r.top)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Take(context.Background(), opts(home), work); !errors.Is(err, ErrBusy) {
		t.Fatalf("a busy work tree gave %v, want ErrBusy", err)
	}
	unlock()
	if _, err := Take(context.Background(), opts(home), work); err != nil {
		t.Fatalf("the next snapshot was refused: %v", err)
	}
}

// A work tree where a content filter applies to a file is not snapshotted,
// and the filter is never run in the real repository; one where a filter is
// configured but no file uses it is snapshotted as usual.
func TestAContentFilterOnAFileMeansNoSnapshotAndNeverRunsTheFilter(t *testing.T) {
	work, home := repo(t)
	marker := filepath.Join(t.TempDir(), "filter-ran")
	git(t, work, "config", "filter.up.clean", "sh -c 'echo ran >> "+filepath.ToSlash(marker)+"; cat'")
	git(t, work, "config", "filter.up.smudge", "cat")
	write(t, work, "a.txt", "changed\n")

	// Configured, but no attribute uses it.
	if _, err := Take(context.Background(), opts(home), work); err != nil {
		t.Fatalf("an unused filter stopped the snapshot: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the filter ran for a file it does not apply to")
	}

	write(t, work, ".gitattributes", "*.txt filter=up\n")
	write(t, work, "a.txt", "changed again\n")
	_ = os.Remove(marker)
	if _, err := Take(context.Background(), opts(home), work); !errors.Is(err, ErrFiltered) {
		t.Fatalf("a filtered file gave %v, want ErrFiltered", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the clean filter ran during the snapshot")
	}
}

// git-lfs is a filter like any other.
func TestAnLFSAttributeMeansNoSnapshot(t *testing.T) {
	work, home := repo(t)
	git(t, work, "config", "filter.lfs.clean", "git-lfs clean -- %f")
	git(t, work, "config", "filter.lfs.smudge", "git-lfs smudge -- %f")
	git(t, work, "config", "filter.lfs.process", "git-lfs filter-process")
	write(t, work, ".gitattributes", "*.bin filter=lfs diff=lfs merge=lfs -text\n")
	write(t, work, "big.bin", "pointer-ish\n")
	if _, err := Take(context.Background(), opts(home), work); !errors.Is(err, ErrFiltered) {
		t.Fatalf("an lfs file gave %v, want ErrFiltered", err)
	}
}
