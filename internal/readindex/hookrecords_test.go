package readindex

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func hookTraceLine(at time.Time, provider, session, stage, outcome, extra string) string {
	return fmt.Sprintf(`{"ts":%q,"pid":1,"proc":"hook","provider":%q,"session_id":%q,"stage":%q,"outcome":%q%s}`+"\n",
		at.Format(time.RFC3339Nano), provider, session, stage, outcome, extra)
}

// seedHookHistory writes a day of trace with observations, hook rows that
// are no observation, and rows of every kind the hook index leaves out.
func seedHookHistory(t *testing.T, f *fixture) {
	t.Helper()
	base := testNow.Add(-2 * time.Hour)
	var b strings.Builder
	b.WriteString(hookTraceLine(base, "codex", "c-old", "hook.in", "ok", ""))
	b.WriteString(hookTraceLine(base.Add(time.Minute), "codex", "c-new", "activity.observed", "received", `,"session_ref":"sref1_x"`))
	// Hook rows that are no observation: a failed parse, an error and a
	// record with no time.
	b.WriteString(hookTraceLine(base.Add(2*time.Minute), "codex", "c-bad", "hook.in", "parse_error", ""))
	b.WriteString(hookTraceLine(base.Add(3*time.Minute), "codex", "c-err", "hook.in", "ok", `,"err":"boom"`))
	b.WriteString(`{"pid":1,"provider":"codex","session_id":"c-zero","stage":"hook.in","outcome":"ok"}` + "\n")
	// Not hook rows at all: a model call and an unsupported provider.
	b.WriteString(hookTraceLine(base.Add(4*time.Minute), "codex", "c-model", "model.call", "ok", ""))
	b.WriteString(hookTraceLine(base.Add(5*time.Minute), "cursor", "x", "hook.in", "ok", ""))
	// An error longer than a stored header keeps is still an error.
	b.WriteString(hookTraceLine(base.Add(6*time.Minute), "codex", "c-long-err", "hook.in", "ok", `,"err":"`+strings.Repeat("e", 8<<10)+`"`))
	b.WriteString(hookTraceLine(base.Add(10*time.Minute), "claude-code", "cc", "hook.in", "ok", `,"detail":{"stdin":"`+strings.Repeat("x", 16<<10)+`"}`))
	// Two observations at one instant: the later line is the newer.
	b.WriteString(hookTraceLine(base.Add(20*time.Minute), "muse", "m-first", "hook.in", "ok", ""))
	b.WriteString(hookTraceLine(base.Add(20*time.Minute), "muse", "m-second", "hook.in", "ok", ""))
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"), b.String())
}

// seededHookRows and seededObservations are what seedHookHistory's rows put
// in the hook index: its nine hook rows, five of them observations.
const seededHookRows, seededObservations = 9, 5

func newestHook(t *testing.T, db *DB, provider string, since, until time.Time) (HookObservation, bool) {
	t.Helper()
	got, ok, err := db.NewestHookObservation(provider, since, until)
	if err != nil {
		t.Fatal(err)
	}
	return got, ok
}

func hookRan(t *testing.T, db *DB, provider, stage string, since time.Time) bool {
	t.Helper()
	ran, err := db.HookRanSince(provider, stage, since)
	if err != nil {
		t.Fatal(err)
	}
	return ran
}

func assertHookCounts(t *testing.T, db *DB, rows, observed int) {
	t.Helper()
	if n := count(t, db, `SELECT COUNT(*) FROM hook_records`); n != rows {
		t.Fatalf("hook_records rows = %d, want %d", n, rows)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM hook_records WHERE observed=1`); n != observed {
		t.Fatalf("observations = %d, want %d", n, observed)
	}
}

func TestHookRecordsAreIndexedAtIngest(t *testing.T) {
	f := newFixture(t)
	seedHookHistory(t, f)
	f.ingest(t)
	if ready, err := f.db.HookRecordsReady(); err != nil || !ready {
		t.Fatalf("ready = %v, %v on a store that was never upgraded", ready, err)
	}
	base := testNow.Add(-2 * time.Hour)
	got, ok := newestHook(t, f.db, "codex", time.Time{}, testNow)
	if !ok || got.SessionID != "c-new" || got.Stage != "activity.observed" || got.Outcome != "received" || got.SessionRef != "sref1_x" || !got.TS.Equal(base.Add(time.Minute)) {
		t.Fatalf("codex = %+v, %v", got, ok)
	}
	if got.TS.Location() != time.UTC {
		t.Fatalf("time %v is not UTC", got.TS)
	}
	// The newest at or before until, and nothing before since.
	if got, ok := newestHook(t, f.db, "codex", time.Time{}, base.Add(30*time.Second)); !ok || got.SessionID != "c-old" {
		t.Fatalf("codex before its newest = %+v, %v", got, ok)
	}
	if got, ok := newestHook(t, f.db, "codex", base.Add(time.Minute), testNow); !ok || got.SessionID != "c-new" {
		t.Fatalf("codex since its newest (inclusive) = %+v, %v", got, ok)
	}
	if got, ok := newestHook(t, f.db, "codex", base.Add(time.Minute+time.Nanosecond), testNow); ok {
		t.Fatalf("codex past its newest = %+v", got)
	}
	if got, ok := newestHook(t, f.db, "claude-code", time.Time{}, testNow); !ok || got.SessionID != "cc" {
		t.Fatalf("claude-code behind a long body = %+v, %v", got, ok)
	}
	if got, ok := newestHook(t, f.db, "muse", time.Time{}, testNow); !ok || got.SessionID != "m-second" {
		t.Fatalf("muse tie = %+v, %v, want the later line", got, ok)
	}
	if got, ok := newestHook(t, f.db, "cursor", time.Time{}, testNow); ok {
		t.Fatalf("an unsupported provider was indexed: %+v", got)
	}
	assertHookCounts(t, f.db, seededHookRows, seededObservations)
}

// A hook that ran is any hook row of the stage, observation or not.
func TestHookRanSinceCountsEveryHookRow(t *testing.T) {
	f := newFixture(t)
	seedHookHistory(t, f)
	f.ingest(t)
	base := testNow.Add(-2 * time.Hour)
	for _, tc := range []struct {
		provider, stage string
		since           time.Time
		want            bool
	}{
		{"codex", trace.StageHookIn, base.Add(2 * time.Minute), true},  // the failed parse
		{"codex", trace.StageHookIn, base.Add(6 * time.Minute), true},  // the long error, inclusive
		{"codex", trace.StageHookIn, base.Add(7 * time.Minute), false}, // only the model call after
		{"codex", "activity.observed", base, true},
		{"codex", "activity.observed", base.Add(2 * time.Minute), false},
		{"muse", trace.StageHookIn, base.Add(20 * time.Minute), true},
		{"cursor", trace.StageHookIn, time.Time{}, false},
	} {
		if got := hookRan(t, f.db, tc.provider, tc.stage, tc.since); got != tc.want {
			t.Errorf("%s %s since %v = %v, want %v", tc.provider, tc.stage, tc.since, got, tc.want)
		}
	}
}

// A trace row deleted (retention, a replaced file) takes its hook row with
// it.
func TestHookRecordsLeaveWithTheirTraceRows(t *testing.T) {
	f := newFixture(t)
	seedHookHistory(t, f)
	f.ingest(t)
	mustExec(t, f.db, `DELETE FROM trace WHERE session_id='c-new'`)
	if got, ok := newestHook(t, f.db, "codex", time.Time{}, testNow); !ok || got.SessionID != "c-old" {
		t.Fatalf("codex after its newest row left = %+v, %v", got, ok)
	}
	mustExec(t, f.db, `DELETE FROM trace`)
	assertHookCounts(t, f.db, 0, 0)
}

// pendingHookBackfill makes f's store look like one upgraded from a version
// without the hook index: every trace row is there, no hook row.
func pendingHookBackfill(t *testing.T, f *fixture) {
	t.Helper()
	mustExec(t, f.db, `DELETE FROM hook_records`)
	mustExec(t, f.db, `INSERT OR REPLACE INTO meta(key, value) VALUES('hook_records_backfill', (SELECT CAST(MAX(rowid) AS TEXT) FROM trace))`)
}

func TestHookRecordsBackfillInBoundedPasses(t *testing.T) {
	f := newFixture(t)
	seedHookHistory(t, f)
	f.ingest(t)
	want := map[string]HookObservation{}
	for _, p := range []string{"claude-code", "codex", "muse"} {
		want[p], _ = newestHook(t, f.db, p, time.Time{}, testNow)
	}
	pendingHookBackfill(t, f)
	if ready, err := f.db.HookRecordsReady(); err != nil || ready {
		t.Fatalf("ready = %v, %v with the backfill pending", ready, err)
	}
	prev := hookBackfillBatch
	hookBackfillBatch = 2
	t.Cleanup(func() { hookBackfillBatch = prev })
	// A pass past its deadline still makes progress: one batch.
	passes := 0
	for {
		done, err := f.db.backfillHookRecords(time.Now().Add(-time.Second))
		if err != nil {
			t.Fatal(err)
		}
		passes++
		if done {
			break
		}
		if passes > 100 {
			t.Fatal("the backfill never finished")
		}
	}
	if passes < 3 {
		t.Fatalf("passes = %d, want one batch per pass", passes)
	}
	if ready, err := f.db.HookRecordsReady(); err != nil || !ready {
		t.Fatalf("ready = %v, %v after the backfill", ready, err)
	}
	for p, w := range want {
		if got, _ := newestHook(t, f.db, p, time.Time{}, testNow); got != w {
			t.Fatalf("%s after the backfill = %+v, want %+v as ingest indexed it", p, got, w)
		}
	}
	assertHookCounts(t, f.db, seededHookRows, seededObservations)
}

// The ingest runs the backfill; rows ingested meanwhile are indexed by the
// ingest itself and never twice.
func TestIngestRunsTheHookBackfill(t *testing.T) {
	f := newFixture(t)
	seedHookHistory(t, f)
	f.ingest(t)
	pendingHookBackfill(t, f)
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"), hookTraceLine(testNow.Add(-time.Minute), "codex", "c-latest", "hook.in", "ok", ""))
	f.ingest(t)
	if ready, err := f.db.HookRecordsReady(); err != nil || !ready {
		t.Fatalf("ready = %v, %v after an ingest", ready, err)
	}
	if got, ok := newestHook(t, f.db, "codex", time.Time{}, testNow); !ok || got.SessionID != "c-latest" {
		t.Fatalf("codex = %+v, %v", got, ok)
	}
	assertHookCounts(t, f.db, seededHookRows+1, seededObservations+1)
}

// Upgrading a store from the version before the hook index keeps every trace
// row and leaves the index to the ingest's backfill.
func TestUpgradeMarksTheHookBackfillPending(t *testing.T) {
	f := newFixture(t)
	seedHookHistory(t, f)
	f.ingest(t)
	mustExec(t, f.db, `DROP TRIGGER hook_records_unlink`)
	mustExec(t, f.db, `DROP TABLE hook_records`)
	mustExec(t, f.db, `UPDATE meta SET value=? WHERE key='schema_version'`, strconv.Itoa(hookRecordsUpgradeFrom))
	traceRows := count(t, f.db, `SELECT COUNT(*) FROM trace`)
	f.db.Close()
	db, err := Open(f.home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f.db = db
	if v := timelineMeta(t, db, "schema_version"); v != strconv.Itoa(schemaVersion) {
		t.Fatalf("schema_version = %s", v)
	}
	if n := count(t, db, `SELECT COUNT(*) FROM trace`); n != traceRows {
		t.Fatalf("trace rows = %d after the upgrade, want %d", n, traceRows)
	}
	if ready, err := db.HookRecordsReady(); err != nil || ready {
		t.Fatalf("ready = %v, %v right after the upgrade", ready, err)
	}
	f.ingest(t)
	if got, ok := newestHook(t, db, "codex", time.Time{}, testNow); !ok || got.SessionID != "c-new" {
		t.Fatalf("codex after the backfill = %+v, %v", got, ok)
	}
	assertHookCounts(t, db, seededHookRows, seededObservations)
}

// The lookups read the hook index, never the trace: their cost does not grow
// with the trace, and a provider with no observation at all (the case that
// read every trace row) is answered from the index too.
func TestHookLookupsIgnoreTraceSize(t *testing.T) {
	f := newFixture(t)
	seedHookHistory(t, f)
	f.ingest(t)
	tx, err := f.db.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO trace(file_key,offset,ts_ns,session_id,run_id,source,lms,line,provider) VALUES('filler.jsonl',?,?,'s','','model',0,?,'claude-code')`)
	if err != nil {
		t.Fatal(err)
	}
	blob := encodeLine([]byte(`{"stage":"model.call","detail":{"body":"` + strings.Repeat("x", 512) + `"}}`))
	for i := range 100_000 {
		if _, err := stmt.Exec(i, testNow.Add(-time.Duration(i)*time.Millisecond).UnixNano(), blob); err != nil {
			t.Fatal(err)
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// The trace is read only by rowid, for the one row returned.
	if plan := strings.Join(queryPlan(t, f.db.sql, strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(newestHookQuery, "?1", "'codex'"), "?2", "0"), "?3", "1")), "\n"); !strings.Contains(plan, "USING COVERING INDEX hook_records_observed") ||
		!strings.Contains(plan, "SEARCH t USING INTEGER PRIMARY KEY (rowid=?)") || strings.Contains(plan, "SCAN") {
		t.Fatalf("newest observation plan:\n%s", plan)
	}
	if plan := strings.Join(queryPlan(t, f.db.sql, strings.NewReplacer("provider=?", "provider='codex'", "stage=?", "stage='hook.in'", "ts_ns>=?", "ts_ns>=0").Replace(hookRanQuery)), "\n"); !strings.Contains(plan, "USING COVERING INDEX hook_records_ran") || strings.Contains(plan, "trace") {
		t.Fatalf("hook ran plan:\n%s", plan)
	}
	start := time.Now()
	for range 100 {
		if got, ok := newestHook(t, f.db, "unused", time.Time{}, testNow); ok {
			t.Fatalf("unused provider = %+v", got)
		}
		if _, ok := newestHook(t, f.db, "codex", time.Time{}, testNow); !ok {
			t.Fatal("codex lost")
		}
		if hookRan(t, f.db, "unused", trace.StageHookIn, time.Time{}) {
			t.Fatal("unused provider ran")
		}
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("300 lookups over 100k trace rows took %v", took)
	}
}

// Reads map the store instead of copying each page through a read call, on
// the writer's connection and the timeline's read-only one alike. A platform
// whose SQLite cannot map files reads as before.
func TestStoreConnectionsMapTheFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("memory-mapped reads are not asserted on windows")
	}
	if sealvfs.Key != nil {
		t.Skip("an encrypted store is read through its cipher, never mapped")
	}
	f := newFixture(t)
	if n := count(t, f.db, `PRAGMA mmap_size`); n != storeMmapBytes {
		t.Fatalf("store mmap_size = %d, want %d", n, storeMmapBytes)
	}
	s, tx, err := f.db.timelineTransaction(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`PRAGMA mmap_size`).Scan(&n); err != nil || n != storeMmapBytes {
		t.Fatalf("timeline mmap_size = %d, %v; want %d", n, err, storeMmapBytes)
	}
}

func TestSubagentHookSurvivesBusyHistoryAndUpgrade(t *testing.T) {
	f := newFixture(t)
	var b strings.Builder
	b.WriteString(hookTraceLine(testNow.Add(-time.Hour), "claude-code", "parent", "hook.in", "ok", `,"event_type":"SubagentStart","detail":{"subagent_id":"child"}`))
	for i := range 1025 {
		b.WriteString(hookTraceLine(testNow.Add(time.Duration(i-1025)*time.Second), "claude-code", "parent", "hook.in", "ok", `,"event_type":"PostToolUse"`))
	}
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"), b.String())
	f.ingest(t)
	check := func() {
		var children []any
		f.db.SubagentHooks("claude-code", func(r trace.Record) { children = append(children, r.Detail["subagent_id"]) })
		if len(children) != 1 || children[0] != "child" {
			t.Fatalf("children: %v", children)
		}
	}
	check()
	mustExec(t, f.db, `DROP INDEX hook_records_subagent`)
	mustExec(t, f.db, `ALTER TABLE hook_records DROP COLUMN subagent`)
	mustExec(t, f.db, `UPDATE meta SET value=? WHERE key='schema_version'`, strconv.Itoa(subagentUpgradeFrom))
	f.db.Close()
	db, err := Open(f.home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f.db = db
	if done, err := db.backfillHookRecords(time.Now().Add(10 * time.Second)); err != nil || !done {
		t.Fatalf("backfill %v %v", done, err)
	}
	check()
	assertHookCounts(t, db, 1026, 1026)
}
