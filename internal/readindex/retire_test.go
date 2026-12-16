package readindex

import (
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
)

func removeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func setMtime(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, os.ErrNotExist)
}

func TestRetireJournalsDeletesOnlyIngestedClosedJournals(t *testing.T) {
	f := newFixture(t)
	f.src.AdvisoryPath = filepath.Join(filepath.Dir(f.src.EnforcementPath), "advisories.jsonl")
	f.src.AlignmentDir = intervention.Dir(f.home)
	dir := filepath.Dir(f.src.EnforcementPath)
	today, yesterday, older := testNow.Format(time.DateOnly), testNow.AddDate(0, 0, -1).Format(time.DateOnly), testNow.AddDate(0, 0, -2).Format(time.DateOnly)
	old := testNow.Add(-2 * time.Hour)
	at := testNow.Add(-3 * time.Hour)

	enfLegacy := f.src.EnforcementPath
	enfPast := filepath.Join(dir, "enforcements-"+yesterday+".jsonl")
	enfPastPart := filepath.Join(dir, "enforcements-"+yesterday+".1.jsonl")
	enfToday := filepath.Join(dir, "enforcements-"+today+".jsonl")
	enfRecent := filepath.Join(dir, "enforcements-"+older+".jsonl")
	enfPartial := filepath.Join(dir, "enforcements-"+older+".1.jsonl")
	enfGrown := filepath.Join(dir, "enforcements-"+older+".2.jsonl")
	for _, p := range []string{enfLegacy, enfPast, enfPastPart, enfToday, enfRecent, enfGrown} {
		appendFile(t, p, enforcementLine(at, 1)+"\n")
	}
	appendFile(t, enfPartial, enforcementLine(at, 1)+"\n"+enforcementLine(at, 2)[:12])
	advOld := filepath.Join(dir, "advisories-"+older+".jsonl")
	advPast := filepath.Join(dir, "advisories-"+yesterday+".jsonl")
	advToday := filepath.Join(dir, "advisories-"+today+".jsonl")
	advLegacy := f.src.AdvisoryPath
	for _, p := range []string{advOld, advPast, advToday, advLegacy} {
		appendFile(t, p, advisoryLine(at, 1)+"\n")
	}
	if err := os.MkdirAll(f.src.TraceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	gzTrace := func(day string) string {
		p := filepath.Join(f.src.TraceDir, "trace-"+day+".jsonl.gz")
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		zw.Write([]byte(traceLine(at.AddDate(0, 0, -1), "s1", "hook.in") + "\n"))
		zw.Close()
		if err := os.WriteFile(p, gz.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	traceOldGz, tracePastGz := gzTrace(older), gzTrace(yesterday)
	traceOld := filepath.Join(f.src.TraceDir, "trace-"+older+".p001.jsonl")
	traceToday := filepath.Join(f.src.TraceDir, "trace-"+today+".jsonl")
	traceTodayNewest := filepath.Join(f.src.TraceDir, "trace-"+today+".p001.jsonl")
	traceUndated := filepath.Join(f.src.TraceDir, "trace.jsonl")
	lmsOld := filepath.Join(f.src.TraceDir, "lms", "trace-00000000000000000001-000001.jsonl")
	lmsNewest := filepath.Join(f.src.TraceDir, "lms", "trace-00000000000000000002-000001.jsonl")
	for _, p := range []string{traceOld, traceToday, traceTodayNewest, traceUndated, lmsOld, lmsNewest} {
		appendFile(t, p, traceLine(at, "s1", "hook.in")+"\n")
	}
	appendN(t, f.storeDir, "s1", 0, 2, at)
	findings := filepath.Join(f.src.FindingsDir, "s1.jsonl")
	if err := intervention.Append(f.home, intervention.Entry{ID: "e1", SessionID: "s1", Provider: "codex", Cause: "drift",
		Outcome: intervention.Blocked, Policy: "block", At: at, ActionKey: strings.Repeat("a", 64), GoalRevision: 1}); err != nil {
		t.Fatal(err)
	}
	shard := filepath.Join(f.src.AlignmentDir, intervention.FileName(at))
	for _, p := range []string{enfLegacy, enfPast, enfPastPart, enfToday, enfPartial, enfGrown, advOld, advPast, advToday, advLegacy, traceOldGz, tracePastGz, traceOld, traceToday, traceTodayNewest, traceUndated, lmsOld, lmsNewest, findings, shard} {
		setMtime(t, p, old)
	}
	setMtime(t, enfRecent, testNow.Add(-30*time.Minute))
	f.ingest(t)
	// Appended after its ingest: not at its cursor any more.
	appendFile(t, enfGrown, enforcementLine(at, 3)+"\n")
	setMtime(t, enfGrown, old)
	before := map[string]int{}
	for _, table := range []string{"trace", "enforcements", "advisories", "findings", "alignment"} {
		before[table] = count(t, f.db, `SELECT COUNT(*) FROM `+table)
	}

	removed, err := f.db.RetireJournals(f.src, testNow)
	if err != nil {
		t.Fatal(err)
	}
	// Kept although ingested and idle: the undated legacy sinks (an older
	// binary or the git action may still append to them), advisories under
	// two UTC days old (hooks still read them), trace parts of today and
	// yesterday (a writer may still pick one), and an undated trace file.
	want := []string{enfPast, enfPastPart, advOld, traceOldGz, traceOld, lmsOld}
	slices.Sort(want)
	slices.Sort(removed)
	if !slices.Equal(removed, want) {
		t.Fatalf("removed\n  %v\nwant\n  %v", removed, want)
	}
	for _, p := range want {
		if exists(p) {
			t.Fatalf("%s reported removed but still exists", p)
		}
	}
	for _, p := range []string{enfLegacy, enfToday, enfRecent, enfPartial, enfGrown, advPast, advToday, advLegacy, tracePastGz, traceToday, traceTodayNewest, traceUndated, lmsNewest, findings, shard} {
		if !exists(p) {
			t.Fatalf("%s was deleted", p)
		}
	}
	// The rows stay: the store is the record.
	f.ingest(t)
	for table, n := range before {
		after := count(t, f.db, `SELECT COUNT(*) FROM `+table)
		if table == "enforcements" {
			n++ // the line appended to enfGrown
		}
		if after != n {
			t.Fatalf("%s rows %d -> %d after retiring journals", table, n, after)
		}
	}
	// The grown segment, now ingested to its end, goes on the next pass.
	setMtime(t, enfGrown, old)
	f.ingest(t)
	if again, err := f.db.RetireJournals(f.src, testNow); err != nil || !slices.Equal(again, []string{enfGrown}) {
		t.Fatalf("second pass removed %v, %v; want only %s", again, err, enfGrown)
	}
}

func TestRetireJournalsLeavesUningestedFiles(t *testing.T) {
	f := newFixture(t)
	yesterday := testNow.AddDate(0, 0, -1).Format(time.DateOnly)
	p := filepath.Join(filepath.Dir(f.src.EnforcementPath), "enforcements-"+yesterday+".jsonl")
	appendFile(t, p, enforcementLine(testNow.AddDate(0, 0, -1), 1)+"\n")
	setMtime(t, p, testNow.Add(-5*time.Hour))
	removed, err := f.db.RetireJournals(f.src, testNow)
	if err != nil || len(removed) != 0 || !exists(p) {
		t.Fatalf("an unread segment was retired: %v %v", removed, err)
	}
}

// A full, idle part of today that is not the newest is still a part the trace
// writer may pick again (it writes to the first part that does not exist or
// has room), so it is not retired, and a line written to it adds to its rows.
func TestTodaysTracePartIsNotRetiredAndKeepsItsRows(t *testing.T) {
	f := newFixture(t)
	today := testNow.Format(time.DateOnly)
	at := testNow.Add(-3 * time.Hour)
	part0 := filepath.Join(f.src.TraceDir, "trace-"+today+".jsonl")
	part1 := filepath.Join(f.src.TraceDir, "trace-"+today+".p001.jsonl")
	appendFile(t, part0, traceLine(at, "s1", "hook.in")+"\n"+traceLine(at.Add(time.Second), "s1", "hook.out")+"\n")
	appendFile(t, part1, traceLine(at.Add(2*time.Second), "s1", "hook.in")+"\n")
	setMtime(t, part0, testNow.Add(-2*time.Hour))
	f.ingest(t)
	key := `SELECT COUNT(*) FROM trace WHERE file_key='trace-` + today + `.jsonl'`
	before := count(t, f.db, key)
	removed, err := f.db.RetireJournals(f.src, testNow)
	if err != nil || len(removed) != 0 {
		t.Fatalf("removed %v, %v; want nothing", removed, err)
	}
	appendFile(t, part0, traceLine(testNow.Add(-time.Minute), "s2", "hook.in")+"\n")
	f.ingest(t)
	if after := count(t, f.db, key); after != before+1 {
		t.Fatalf("part 0 rows %d -> %d after the writer appended one line", before, after)
	}
}

// The undated legacy enforcement file is never retired: an older binary and
// the git action's own writer still append to it.
func TestLegacyEnforcementFileIsNotRetiredAndKeepsItsRows(t *testing.T) {
	f := newFixture(t)
	at := testNow.Add(-3 * time.Hour)
	appendFile(t, f.src.EnforcementPath, enforcementLine(at, 1)+"\n"+enforcementLine(at, 2)+"\n")
	setMtime(t, f.src.EnforcementPath, testNow.Add(-2*time.Hour))
	f.ingest(t)
	before := count(t, f.db, `SELECT COUNT(*) FROM enforcements`)
	if removed, err := f.db.RetireJournals(f.src, testNow); err != nil || len(removed) != 0 {
		t.Fatalf("removed %v, %v; want nothing", removed, err)
	}
	appendFile(t, f.src.EnforcementPath, enforcementLine(testNow.Add(-time.Minute), 3)+"\n")
	f.ingest(t)
	if after := count(t, f.db, `SELECT COUNT(*) FROM enforcements`); after != before+1 {
		t.Fatalf("enforcement rows %d -> %d", before, after)
	}
}

// A retired journal whose name is written again is a new generation: its
// lines add rows under keys of their own, a replacement of the new file
// resets only the new generation's rows, and the retired generation's rows
// are never touched.
func TestRetiredJournalWrittenAgainIsANewGeneration(t *testing.T) {
	f := newFixture(t)
	old := testNow.AddDate(0, 0, -3)
	day := old.Format(time.DateOnly)
	partName := "trace-" + day + ".p001.jsonl"
	segName := "enforcements-" + day + ".jsonl"
	part := filepath.Join(f.src.TraceDir, partName)
	seg := filepath.Join(filepath.Dir(f.src.EnforcementPath), segName)
	idle := func() {
		for _, p := range []string{part, seg} {
			setMtime(t, p, testNow.Add(-2*time.Hour))
		}
	}
	appendFile(t, part, traceLine(old, "s1", "hook.in")+"\n"+traceLine(old.Add(time.Second), "s1", "hook.out")+"\n")
	appendFile(t, seg, enforcementLine(old, 1)+"\n"+enforcementLine(old, 2)+"\n")
	idle()
	f.ingest(t)
	traceRows := func() int { return count(t, f.db, `SELECT COUNT(*) FROM trace WHERE file_key=?`, partName) }
	enfRows := func() int { return count(t, f.db, `SELECT COUNT(*) FROM enforcements WHERE segment=?`, segName) }
	if traceRows() != 2 || enfRows() != 2 {
		t.Fatalf("first generation: %d trace, %d enforcement rows", traceRows(), enfRows())
	}
	retire := func() {
		t.Helper()
		removed, err := f.db.RetireJournals(f.src, testNow)
		slices.Sort(removed)
		if want := []string{seg, part}; err != nil || !slices.Equal(removed, want) {
			t.Fatalf("removed %v, %v; want %v", removed, err, want)
		}
	}
	retire()

	appendFile(t, part, traceLine(old.Add(time.Minute), "s2", "hook.in")+"\n")
	appendFile(t, seg, enforcementLine(old.Add(time.Minute), 3)+"\n")
	f.ingest(t)
	if traceRows() != 3 || enfRows() != 3 {
		t.Fatalf("second generation: %d trace, %d enforcement rows; want 3 and 3", traceRows(), enfRows())
	}

	// The second generation is rewritten under the same name.
	if err := os.WriteFile(part, []byte(traceLine(old.Add(2*time.Minute), "s3", "hook.in")+"\n"+traceLine(old.Add(3*time.Minute), "s3", "hook.out")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seg, []byte(enforcementLine(old.Add(2*time.Minute), 4)+"\n"+enforcementLine(old.Add(3*time.Minute), 5)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ingest(t)
	if traceRows() != 4 || enfRows() != 4 {
		t.Fatalf("rewritten second generation: %d trace, %d enforcement rows; want 4 and 4", traceRows(), enfRows())
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace WHERE session_id='s1'`); n != 2 {
		t.Fatalf("the retired generation's trace rows = %d, want 2", n)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace WHERE session_id='s2'`); n != 0 {
		t.Fatalf("the replaced second generation kept %d rows", n)
	}

	// Retired a second time and written a third time.
	idle()
	f.ingest(t)
	retire()
	appendFile(t, part, traceLine(old.Add(4*time.Minute), "s4", "hook.in")+"\n")
	appendFile(t, seg, enforcementLine(old.Add(4*time.Minute), 6)+"\n")
	f.ingest(t)
	if traceRows() != 5 || enfRows() != 5 {
		t.Fatalf("third generation: %d trace, %d enforcement rows; want 5 and 5", traceRows(), enfRows())
	}
}

// Hooks read advisory segments by their own cursor, so a segment is retired
// only once its UTC day is at least two days old.
func TestAdvisorySegmentsAreRetiredOnlyTwoUTCDaysOn(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Dir(f.src.EnforcementPath)
	f.src.AdvisoryPath = filepath.Join(dir, "advisories.jsonl")
	// Just past midnight UTC: yesterday's segment is only minutes old.
	now := time.Date(2026, 11, 11, 0, 5, 0, 0, time.UTC)
	var paths []string
	for back := range 3 {
		day := now.AddDate(0, 0, -back)
		p := filepath.Join(dir, "advisories-"+day.Format(time.DateOnly)+".jsonl")
		appendFile(t, p, advisoryLine(day, back)+"\n")
		setMtime(t, p, now.Add(-2*time.Hour))
		paths = append(paths, p)
	}
	if _, err := f.db.Ingest(f.src, now); err != nil {
		t.Fatal(err)
	}
	removed, err := f.db.RetireJournals(f.src, now)
	if err != nil || !slices.Equal(removed, paths[2:]) {
		t.Fatalf("removed %v, %v; want only %v", removed, err, paths[2:])
	}
}
