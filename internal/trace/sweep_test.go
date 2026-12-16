package trace

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

// testRetainDays is the product default window the boundary tests pin.
const testRetainDays = 7

func dayAt(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 15, 0, 0, 0, time.UTC)
}

// Closed days stay plain: the store ingests and then deletes them, so
// compressing them first would only cost a rewrite.
func TestSweepMidnightCrossingLeavesYesterdayPlain(t *testing.T) {
	dir := t.TempDir()
	day1 := dayAt(2026, 9, 26)
	w := &Writer{Dir: dir, Now: func() time.Time { return day1 }}

	w.Emit(Record{Stage: StageLog, Detail: map[string]any{"n": 1}})

	yesterdayFile := filepath.Join(dir, "trace-2026-09-26.jsonl")
	if _, err := os.Stat(yesterdayFile); err != nil {
		t.Fatalf("expected today's (day1) file to exist: %v", err)
	}

	// Cross midnight: same Writer, clock now reports the next day.
	day2 := dayAt(2026, 9, 27)
	w.Now = func() time.Time { return day2 }
	w.Emit(Record{Stage: StageLog, Detail: map[string]any{"n": 2}})

	todayFile := filepath.Join(dir, "trace-2026-09-27.jsonl")
	if _, err := os.Stat(todayFile); err != nil {
		t.Fatalf("expected new day's file to exist: %v", err)
	}
	if _, err := os.Stat(yesterdayFile); err != nil {
		t.Fatalf("yesterday's plain file should still exist before Sweep: %v", err)
	}

	if err := w.Sweep(testRetainDays); err != nil {
		t.Fatalf("Sweep: %v", err)
	}

	if _, err := os.Stat(yesterdayFile); err != nil {
		t.Fatalf("yesterday's plain file should stay: %v", err)
	}
	if _, err := os.Stat(yesterdayFile + ".gz"); !os.IsNotExist(err) {
		t.Fatalf("yesterday was gzipped, err=%v", err)
	}
	if _, err := os.Stat(todayFile); err != nil {
		t.Fatalf("today's plain file must survive Sweep: %v", err)
	}

	recs, skipped, err := Read(dir, nil)
	if err != nil {
		t.Fatalf("Read after sweep: %v", err)
	}
	if skipped != 0 {
		t.Fatalf("skipped = %d, want 0", skipped)
	}
	if len(recs) != 2 {
		t.Fatalf("recs = %d, want 2", len(recs))
	}
}

func TestSweepSecondCallIsNoOp(t *testing.T) {
	dir := t.TempDir()
	day1 := dayAt(2026, 9, 26)
	w := &Writer{Dir: dir, Now: func() time.Time { return day1 }}
	w.Emit(Record{Stage: StageLog})

	day2 := dayAt(2026, 9, 27)
	w.Now = func() time.Time { return day2 }

	if err := w.Sweep(testRetainDays); err != nil {
		t.Fatalf("first Sweep: %v", err)
	}
	entriesAfterFirst, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	before := map[string]int64{}
	for _, e := range entriesAfterFirst {
		info, _ := e.Info()
		before[e.Name()] = info.ModTime().UnixNano()
	}

	if err := w.Sweep(testRetainDays); err != nil {
		t.Fatalf("second Sweep: %v", err)
	}
	entriesAfterSecond, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entriesAfterSecond) != len(entriesAfterFirst) {
		t.Fatalf("second sweep changed file count: before=%d after=%d", len(entriesAfterFirst), len(entriesAfterSecond))
	}
	for _, e := range entriesAfterSecond {
		info, _ := e.Info()
		if before[e.Name()] != info.ModTime().UnixNano() {
			t.Fatalf("second sweep re-touched %s (no-op expected)", e.Name())
		}
	}
}

func TestSweepPruneRetentionBoundary(t *testing.T) {
	dir := t.TempDir()
	today := dayAt(2026, 9, 27)

	// today-6 kept, today-7 deleted (a 7-day window: today + 6 prior days).
	kept := today.AddDate(0, 0, -6)
	deleted := today.AddDate(0, 0, -7)

	for _, d := range []time.Time{kept, deleted} {
		name := "trace-" + d.Format(dateLayout) + ".jsonl"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"stage":"log"}`+"\n"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	// A day an older version gzipped is pruned the same way.
	if err := os.WriteFile(filepath.Join(dir, "trace-"+deleted.Format(dateLayout)+".p001.jsonl.gz"), []byte("gz"), 0o600); err != nil {
		t.Fatal(err)
	}

	w := &Writer{Dir: dir, Now: func() time.Time { return today }}
	if err := w.Sweep(testRetainDays); err != nil {
		t.Fatalf("Sweep: %v", err)
	}

	keptPlain := filepath.Join(dir, "trace-"+kept.Format(dateLayout)+".jsonl")
	if _, err := os.Stat(keptPlain); err != nil {
		t.Fatalf("today-6 file should survive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "trace-"+deleted.Format(dateLayout)+".p001.jsonl.gz")); !os.IsNotExist(err) {
		t.Fatalf("today-7 gzipped part should be deleted, err=%v", err)
	}
	deletedPlain := filepath.Join(dir, "trace-"+deleted.Format(dateLayout)+".jsonl")
	deletedGz := deletedPlain + ".gz"
	if _, err := os.Stat(deletedPlain); !os.IsNotExist(err) {
		t.Fatalf("today-7 plain file should be deleted, err=%v", err)
	}
	if _, err := os.Stat(deletedGz); !os.IsNotExist(err) {
		t.Fatalf("today-7 gz file should be deleted, err=%v", err)
	}
}

func TestSweepSkipsWhenLockHeldByAnother(t *testing.T) {
	dir := t.TempDir()
	today := dayAt(2026, 9, 27)
	yesterday := today.AddDate(0, 0, -1)

	name := filepath.Join(dir, "trace-"+yesterday.Format(dateLayout)+".jsonl")
	if err := os.WriteFile(name, []byte(`{"stage":"log"}`+"\n"), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	other := flock.New(filepath.Join(dir, ".rotate.lock"))
	locked, err := other.TryLock()
	if err != nil || !locked {
		t.Fatalf("failed to take competing lock: locked=%v err=%v", locked, err)
	}
	defer other.Unlock()

	w := &Writer{Dir: dir, Now: func() time.Time { return today }}
	if err := w.Sweep(testRetainDays); err != nil {
		t.Fatalf("Sweep should skip without error when lock is held, got: %v", err)
	}

	// Nothing should have been gzipped: the plain file is untouched.
	if _, err := os.Stat(name); err != nil {
		t.Fatalf("plain file should still exist untouched: %v", err)
	}
	if _, err := os.Stat(name + ".gz"); !os.IsNotExist(err) {
		t.Fatalf("no gz should have been produced while lock was held")
	}
}

// Size never deletes a day inside the retention window: the window is the
// promise, and the store warns past its soft limit instead.
func TestSweepNeverPrunesInsideTheWindowForSize(t *testing.T) {
	dir := t.TempDir()
	today := dayAt(2026, 9, 27)
	var names []string
	for _, d := range []time.Time{today.AddDate(0, 0, -3), today.AddDate(0, 0, -2), today.AddDate(0, 0, -1), today} {
		name := filepath.Join(dir, "trace-"+d.Format(dateLayout)+".jsonl")
		f, err := os.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		// Sparse: past the old 512 MiB directory budget without writing it.
		if err := f.Truncate(200 << 20); err != nil {
			t.Fatal(err)
		}
		f.Close()
		names = append(names, name)
	}
	w := &Writer{Dir: dir, Now: func() time.Time { return today }}
	if err := w.Sweep(testRetainDays); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	for _, name := range names {
		if _, err := os.Stat(name); err != nil {
			t.Fatalf("a day inside the window was pruned for size: %v", err)
		}
	}
}

func TestSweepFollowsConfiguredWindow(t *testing.T) {
	today := dayAt(2026, 9, 27)
	old := "trace-" + today.AddDate(0, 0, -10).Format(dateLayout) + ".jsonl"
	for _, tc := range []struct {
		days int
		kept bool
	}{{7, false}, {30, true}, {11, true}, {10, false}} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, old), []byte(`{"stage":"log"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		w := &Writer{Dir: dir, Now: func() time.Time { return today }}
		if err := w.Sweep(tc.days); err != nil {
			t.Fatalf("Sweep(%d): %v", tc.days, err)
		}
		_, err := os.Stat(filepath.Join(dir, old))
		if kept := err == nil; kept != tc.kept {
			t.Errorf("%d-day window: a 10-day-old file kept=%v, want %v", tc.days, kept, tc.kept)
		}
	}
}

func TestSweepWindowBelowOneDayKeepsToday(t *testing.T) {
	dir := t.TempDir()
	today := dayAt(2026, 9, 27)
	name := filepath.Join(dir, "trace-"+today.Format(dateLayout)+".jsonl")
	if err := os.WriteFile(name, []byte(`{"stage":"log"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &Writer{Dir: dir, Now: func() time.Time { return today }}
	if err := w.Sweep(0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(name); err != nil {
		t.Fatalf("a zero window removed today's file: %v", err)
	}
}
