package readindex

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
)

// dayRollup folds a day into one rollup row per day, so a test can see a
// folded day.
func dayRollup(day time.Time, findings []FindingRow, enforcement [][]byte) ([]RuleRollup, error) {
	return []RuleRollup{{Kind: "safety", Rule: "r", Blocked: len(findings) + len(enforcement), LastAt: day}}, nil
}

// Returning freed pages to the file system holds the write lock, so a pass
// returns at most vacuumPagesPerPass of them; later passes return the rest,
// even when they prune nothing themselves.
func TestRetentionVacuumIsBoundedPerPass(t *testing.T) {
	f := newFixture(t)
	old := vacuumPagesPerPass
	vacuumPagesPerPass = 8
	t.Cleanup(func() { vacuumPagesPerPass = old })
	stale := testNow.AddDate(0, 0, -30).UnixNano()
	for i := range 40 {
		mustExec(t, f.db, `INSERT INTO trace(file_key,offset,ts_ns,session_id,run_id,source,lms,line) VALUES('trace-old.jsonl',?,?,'s','','hook',0,randomblob(64000))`, i, stale)
	}
	pages := func() (total, free int) {
		return count(t, f.db, `PRAGMA page_count`), count(t, f.db, `PRAGMA freelist_count`)
	}
	before, _ := pages()
	passes := 0
	for {
		if err := f.db.applyRetention(f.src, testNow, false); err != nil {
			t.Fatal(err)
		}
		passes++
		total, free := pages()
		if before-total > vacuumPagesPerPass {
			t.Fatalf("pass %d returned %d pages, past the bound of %d", passes, before-total, vacuumPagesPerPass)
		}
		if free == 0 {
			break
		}
		if total == before {
			t.Fatalf("pass %d returned no page while %d are free", passes, free)
		}
		before = total
		if passes > 10000 {
			t.Fatal("free pages were never returned")
		}
	}
	if passes < 2 {
		t.Fatal("one pass returned every freed page")
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace`); n != 0 {
		t.Fatalf("%d stale rows were kept", n)
	}
}

func advisoryLine(at time.Time, n int) string {
	return fmt.Sprintf(`{"event_id":"e%d","session_id":"s","event_type":"x","verdict":"BLOCK","would_block":true,"ts":%q}`, n, at.Format(time.RFC3339Nano))
}

// retentionFixture writes one record per day for days days ending on last's
// UTC day, into every table the store prunes.
func retentionFixture(t *testing.T, last time.Time, days int) *fixture {
	t.Helper()
	f := newFixture(t)
	f.src.RetentionDays = 7
	f.src.Rollup = dayRollup
	f.src.AlignmentDir = intervention.Dir(f.home)
	f.src.AdvisoryPath = filepath.Join(filepath.Dir(f.src.EnforcementPath), "advisories.jsonl")
	dir := filepath.Dir(f.src.EnforcementPath)
	for i := range days {
		at := UTCDay(last).AddDate(0, 0, -i).Add(6 * time.Hour)
		day := at.Format(time.DateOnly)
		appendFile(t, filepath.Join(f.src.TraceDir, "trace-"+day+".jsonl"), traceLine(at, "s1", "hook.in")+"\n")
		appendN(t, f.storeDir, "s1", i*10, 1, at)
		appendFile(t, filepath.Join(dir, "enforcements-"+day+".jsonl"), enforcementLine(at, i)+"\n")
		appendFile(t, filepath.Join(dir, "advisories-"+day+".jsonl"), advisoryLine(at, i)+"\n")
		e := intervention.Entry{ID: fmt.Sprintf("e-%d", i), SessionID: "s1", Provider: "codex", Cause: "drift",
			Outcome: intervention.Blocked, Policy: "block", At: at, ActionKey: strings.Repeat("a", 64), GoalRevision: 1}
		if err := intervention.Append(f.home, e); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// perDay counts table's rows on each of the days days ending on last's day,
// oldest first.
func perDay(t *testing.T, f *fixture, table string, last time.Time, days int) []int {
	t.Helper()
	out := make([]int, days)
	for i := range days {
		from := UTCDay(last).AddDate(0, 0, -(days - 1 - i))
		out[i] = count(t, f.db, `SELECT COUNT(*) FROM `+table+` WHERE ts_ns >= ? AND ts_ns < ?`, from.UnixNano(), from.AddDate(0, 0, 1).UnixNano())
	}
	return out
}

func TestRollingRetentionRemovesOnlyTheOldestDay(t *testing.T) {
	day8 := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	f := retentionFixture(t, day8, 8)
	if _, err := f.db.Ingest(f.src, day8.AddDate(0, 0, -1)); err != nil {
		t.Fatal(err)
	}
	// On day 7 every day so far is kept (alignment lists no future shard).
	for _, table := range []string{"trace", "findings", "enforcements", "advisories", "alignment"} {
		if got := perDay(t, f, table, day8, 8)[:7]; fmt.Sprint(got) != "[1 1 1 1 1 1 1]" {
			t.Fatalf("%s before day 8: %v", table, got)
		}
	}
	if _, err := f.db.Ingest(f.src, day8); err != nil {
		t.Fatal(err)
	}
	for table, want := range map[string]string{
		"trace": "[0 1 1 1 1 1 1 1]", "findings": "[0 1 1 1 1 1 1 1]", "enforcements": "[0 1 1 1 1 1 1 1]",
		"alignment": "[0 1 1 1 1 1 1 1]", "advisories": "[1 1 1 1 1 1 1 1]",
	} {
		if got := perDay(t, f, table, day8, 8); fmt.Sprint(got) != want {
			t.Fatalf("%s after day 8: %v, want %s", table, got, want)
		}
	}
	// Day 1's findings and enforcement live on in its rollup.
	day1 := UTCDay(day8).AddDate(0, 0, -7)
	if got, err := f.db.RuleRollups(day1, day1.AddDate(0, 0, 1)); err != nil || len(got) != 1 || got[0].Blocked != 2 {
		t.Fatalf("day 1 rollup = %+v, %v", got, err)
	}
	// Days 2–8 read back through the readers.
	day2 := day1.AddDate(0, 0, 1)
	if lines, err := f.db.TraceLines(f.src.TraceDir, time.Time{}, "s1"); err != nil || len(lines) != 7 {
		t.Fatalf("trace lines = %d, %v", len(lines), err)
	}
	if rows, err := f.db.FindingsSince(day2); err != nil || len(rows) != 7 {
		t.Fatalf("findings = %d, %v", len(rows), err)
	}
	if lines, err := f.db.EnforcementLinesSince(day2); err != nil || len(lines) != 7 {
		t.Fatalf("enforcements = %d, %v", len(lines), err)
	}
	if lines, err := f.db.AdvisoryLinesSince(time.Time{}); err != nil || len(lines) != 8 {
		t.Fatalf("advisories = %d, %v", len(lines), err)
	}
	if got, err := f.db.Alignment(day2, day8, 7*24*time.Hour); err != nil || len(got) != 7 {
		t.Fatalf("alignment = %d, %v", len(got), err)
	}
}

func TestStoreOverTheSoftLimitDeletesNothingInsideTheWindow(t *testing.T) {
	day8 := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	f := retentionFixture(t, day8, 7)
	prev := fileSize
	fileSize = func(string) (int64, error) { return devconfig.StoreSoftLimitBytes, nil }
	t.Cleanup(func() { fileSize = prev })
	if n, err := StoreBytes(f.home); err != nil || n <= devconfig.StoreSoftLimitBytes {
		t.Fatalf("StoreBytes = %d, %v; want past the soft limit", n, err)
	}
	f.ingest(t)
	if _, err := f.db.Ingest(f.src, day8); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"trace", "findings", "enforcements", "advisories", "alignment"} {
		if got := perDay(t, f, table, day8, 7); fmt.Sprint(got) != "[1 1 1 1 1 1 1]" {
			t.Fatalf("%s: %v; a day inside the window was deleted", table, got)
		}
	}
}

func TestStoreBytesCountsTheDatabaseAndItsLog(t *testing.T) {
	f := newFixture(t)
	n, err := StoreBytes(f.home)
	if err != nil || n <= 0 {
		t.Fatalf("StoreBytes = %d, %v", n, err)
	}
	if n, err := StoreBytes(t.TempDir()); err != nil || n != 0 {
		t.Fatalf("missing store = %d, %v", n, err)
	}
}

func TestDecisionRowsOutliveContentRows(t *testing.T) {
	f := newFixture(t)
	f.src.RetentionDays = 7
	f.src.AdvisoryPath = filepath.Join(filepath.Dir(f.src.EnforcementPath), "advisories.jsonl")
	old := testNow.AddDate(0, 0, -30)
	body := bigString("old body")
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-"+old.Format(time.DateOnly)+".jsonl"),
		fmt.Sprintf(`{"ts":%q,"pid":1,"proc":"openbox","session_id":"s1","stage":"relay","detail":{"request":%s}}`, old.Format(time.RFC3339Nano), body)+"\n")
	appendFile(t, filepath.Join(filepath.Dir(f.src.AdvisoryPath), "advisories-"+old.Format(time.DateOnly)+".jsonl"), advisoryLine(old, 1)+"\n")
	if _, err := f.db.Ingest(f.src, old); err != nil {
		t.Fatal(err)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM bodies`); n != 1 {
		t.Fatalf("bodies = %d", n)
	}
	f.ingest(t)
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace`); n != 0 {
		t.Fatalf("a trace row older than the window stayed: %d", n)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM bodies`) + count(t, f.db, `SELECT COUNT(*) FROM trace_bodies`); n != 0 {
		t.Fatalf("an unreferenced body stayed: %d", n)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM advisories`); n != 1 {
		t.Fatalf("an advisory inside 400 days left: %d", n)
	}
	age399 := UTCDay(old).AddDate(0, 0, 399).Add(23 * time.Hour)
	if _, err := f.db.Ingest(f.src, age399); err != nil {
		t.Fatal(err)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM advisories`); n != 1 {
		t.Fatalf("the advisory left on day 400 of its window: %d", n)
	}
	if _, err := f.db.Ingest(f.src, age399.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM advisories`); n != 0 {
		t.Fatalf("the advisory outlived 400 days: %d", n)
	}
}

func TestRemovedSourceFilesKeepTheirRows(t *testing.T) {
	f := newFixture(t)
	f.src.AdvisoryPath = filepath.Join(filepath.Dir(f.src.EnforcementPath), "advisories.jsonl")
	day := testNow.Format(time.DateOnly)
	dir := filepath.Dir(f.src.EnforcementPath)
	tracePath := filepath.Join(f.src.TraceDir, "trace-"+day+".jsonl")
	appendFile(t, tracePath, traceLine(testNow, "s1", "hook.in")+"\n")
	appendFile(t, filepath.Join(dir, "enforcements-"+day+".jsonl"), enforcementLine(testNow, 1)+"\n")
	appendFile(t, filepath.Join(dir, "advisories-"+day+".jsonl"), advisoryLine(testNow, 1)+"\n")
	appendN(t, f.storeDir, "s1", 0, 2, testNow)
	f.ingest(t)
	for _, p := range []string{tracePath, filepath.Join(dir, "enforcements-"+day+".jsonl"), filepath.Join(dir, "advisories-"+day+".jsonl"), filepath.Join(f.src.FindingsDir, "s1.jsonl")} {
		removeFile(t, p)
	}
	f.ingest(t)
	for table, want := range map[string]int{"trace": 1, "enforcements": 1, "advisories": 1, "findings": 2} {
		if n := count(t, f.db, `SELECT COUNT(*) FROM `+table); n != want {
			t.Fatalf("%s rows = %d after its file left, want %d", table, n, want)
		}
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM cursors`); n != 0 {
		t.Fatalf("cursors of removed files stayed: %d", n)
	}
}
