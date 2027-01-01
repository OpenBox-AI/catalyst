package readindex

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// seedTraceAcrossBatches writes more rows than one EachTrace batch, several
// at one instant, across two files, so ordering ties and batch boundaries
// are both exercised.
func seedTraceAcrossBatches(t *testing.T, f *fixture) int {
	t.Helper()
	var day1, day2 strings.Builder
	n := 0
	for i := range traceScanBatch + 40 {
		at := testNow.Add(-time.Duration(i/3) * time.Second)
		provider := []string{"claude-code", "codex", "muse"}[i%3]
		line := fmt.Sprintf(`{"ts":%q,"pid":1,"proc":"openbox","provider":%q,"session_id":"s%d","stage":"hook.in","outcome":"ok"}`,
			at.Format(time.RFC3339Nano), provider, i%5)
		if i%2 == 0 {
			day1.WriteString(line + "\n")
		} else {
			day2.WriteString(line + "\n")
		}
		n++
	}
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"), day1.String())
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-11.p001.jsonl"), day2.String())
	return n
}

func TestEachTraceMatchesTheFileReaderOrder(t *testing.T) {
	f := newFixture(t)
	n := seedTraceAcrossBatches(t, f)
	f.ingest(t)
	want, _, err := trace.Read(f.src.TraceDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []trace.Record
	if err := f.db.EachTrace(TraceScan{}, func(line []byte) bool {
		var r trace.Record
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("row does not decode: %v", err)
		}
		got = append(got, r)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != n || len(want) != n {
		t.Fatalf("rows = %d, file reader %d, want %d", len(got), len(want), n)
	}
	for i := range want {
		if want[i].TS != got[i].TS || want[i].SessionID != got[i].SessionID || want[i].Provider != got[i].Provider {
			t.Fatalf("row %d = %+v, file reader %+v", i, got[i], want[i])
		}
	}
	var newest []trace.Record
	if err := f.db.EachTrace(TraceScan{Newest: true}, func(line []byte) bool {
		var r trace.Record
		_ = json.Unmarshal(line, &r)
		newest = append(newest, r)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(newest)
	for i := range got {
		if got[i].TS != newest[i].TS || got[i].SessionID != newest[i].SessionID {
			t.Fatalf("newest-first order is not the reverse at %d", i)
		}
	}
}

func TestEachTraceBoundsProvidersAndStops(t *testing.T) {
	f := newFixture(t)
	seedTraceAcrossBatches(t, f)
	f.ingest(t)
	since, until := testNow.Add(-20*time.Second), testNow.Add(-10*time.Second)
	seen := 0
	if err := f.db.EachTrace(TraceScan{Since: since, Until: until, Providers: []string{"codex"}}, func(line []byte) bool {
		var r trace.Record
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		if r.Provider != "codex" || r.TS.Before(since) || r.TS.After(until) {
			t.Fatalf("row outside the scan: %+v", r)
		}
		seen++
		return true
	}); err != nil {
		t.Fatal(err)
	}
	// 11 seconds of rows, three per second, one in three from codex.
	if seen != 11 {
		t.Fatalf("codex rows in the window = %d, want 11", seen)
	}
	calls := 0
	if err := f.db.EachTrace(TraceScan{}, func([]byte) bool { calls++; return calls < 3 }); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("each called %d times after asking to stop at 3", calls)
	}
}

// A scan with a deadline stops once it has passed, between batches, and says
// so: rows it never reached are not "no rows".
func TestEachTraceStopsAtItsDeadline(t *testing.T) {
	f := newFixture(t)
	n := seedTraceAcrossBatches(t, f)
	f.ingest(t)
	calls := 0
	err := f.db.EachTrace(TraceScan{Deadline: time.Now().Add(-time.Second)}, func([]byte) bool { calls++; return true })
	if !errors.Is(err, ErrTraceScanDeadline) || calls != 0 {
		t.Fatalf("past deadline: err=%v calls=%d", err, calls)
	}
	calls = 0
	if err := f.db.EachTrace(TraceScan{Deadline: time.Now().Add(time.Minute)}, func([]byte) bool { calls++; return true }); err != nil || calls != n {
		t.Fatalf("within deadline: err=%v calls=%d, want %d", err, calls, n)
	}
}

func TestEachTraceHeadersLeaveBodiesOut(t *testing.T) {
	f := newFixture(t)
	body := bigString("model request")
	line := fmt.Sprintf(`{"ts":%q,"pid":1,"proc":"openbox","provider":"codex","session_id":"s1","stage":"capture.outcome","outcome":"skipped","detail":{"reason":"no_provider_carrier","request":%s}}`,
		testNow.Format(time.RFC3339Nano), body)
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"), line+"\n")
	f.ingest(t)
	var full, head []byte
	if err := f.db.EachTrace(TraceScan{}, func(l []byte) bool { full = l; return true }); err != nil {
		t.Fatal(err)
	}
	if err := f.db.EachTrace(TraceScan{Headers: true}, func(l []byte) bool { head = l; return true }); err != nil {
		t.Fatal(err)
	}
	if string(full) != line {
		t.Fatal("a whole read does not restore the line")
	}
	var r trace.Record
	if err := json.Unmarshal(head, &r); err != nil {
		t.Fatalf("headers line is not JSON: %v", err)
	}
	if r.Stage != "capture.outcome" || r.Outcome != "skipped" || r.Detail["reason"] != "no_provider_carrier" || r.Detail["request"] != "" {
		t.Fatalf("headers record = %+v", r)
	}
	if len(head) > 1024 {
		t.Fatalf("headers line holds the body: %d bytes", len(head))
	}
	// A prefilter sees the header; a row it keeps is read whole.
	var kept [][]byte
	if err := f.db.EachTrace(TraceScan{Prefilter: func(h []byte) bool { return strings.Contains(string(h), "_carrier") }},
		func(l []byte) bool { kept = append(kept, l); return true }); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || string(kept[0]) != line {
		t.Fatalf("prefiltered rows = %d, want the whole line", len(kept))
	}
	// A needle only the body holds does not pass a header prefilter.
	kept = nil
	if err := f.db.EachTrace(TraceScan{Prefilter: func(h []byte) bool { return strings.Contains(string(h), "model request") }},
		func(l []byte) bool { kept = append(kept, l); return true }); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 0 {
		t.Fatal("a body-only needle passed the header prefilter")
	}
}

func TestEachTraceReadsACorruptRowAsEmpty(t *testing.T) {
	f := newFixture(t)
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"), traceLine(testNow, "s1", "hook.in")+"\n")
	f.ingest(t)
	mustExec(t, f.db, `UPDATE trace SET line = x'02ff00'`)
	var lines [][]byte
	if err := f.db.EachTrace(TraceScan{Headers: true}, func(l []byte) bool { lines = append(lines, l); return true }); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || len(lines[0]) != 0 {
		t.Fatalf("corrupt row read as %q", lines)
	}
}

// A reader that concludes from a record's absence must know whether the
// last ingest read every trace file.
func TestTraceCompleteFollowsTheLastIngest(t *testing.T) {
	f := newFixture(t)
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"), traceLine(testNow, "s1", "hook.in")+"\n")
	f.ingest(t)
	if !f.db.TraceComplete() {
		t.Fatal("a pass that read every trace file reports the trace incomplete")
	}
	broken := filepath.Join(f.src.TraceDir, "trace-2026-11-10.jsonl")
	if err := os.Symlink(filepath.Join(f.src.TraceDir, "missing"), broken); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Ingest(f.src, testNow); err == nil {
		t.Fatal("an unreadable trace file was not reported")
	}
	if f.db.TraceComplete() {
		t.Fatal("a pass that could not read a trace file reports the trace complete")
	}
	// Another handle reading without ingesting sees what the pass published.
	other, err := Open(f.home)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.loadReadiness()
	if other.TraceComplete() {
		t.Fatal("the published readiness hides the incomplete pass")
	}
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	f.ingest(t)
	if !f.db.TraceComplete() {
		t.Fatal("the trace stays incomplete after the unreadable file left")
	}
}

// A machine with no OpenBox home has recorded nothing. Its store answers
// every read with nothing, completely, and writes no file.
func TestOpenEmptyAnswersNothingAndWritesNothing(t *testing.T) {
	wd := t.TempDir()
	t.Chdir(wd)
	db, err := OpenEmpty()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if rows, err := db.FindingsSince(time.Time{}); err != nil || len(rows) != 0 {
		t.Fatalf("findings = %v, %v", rows, err)
	}
	if lines, err := db.NewestEnforcementLines(5); err != nil || len(lines) != 0 {
		t.Fatalf("enforcement = %q, %v", lines, err)
	}
	if err := db.EachTrace(TraceScan{}, func([]byte) bool { t.Fatal("a trace row in an empty store"); return false }); err != nil {
		t.Fatal(err)
	}
	if history, err := db.Alignment(time.Time{}, testNow, 7*24*time.Hour); err != nil || len(history) != 0 {
		t.Fatalf("alignment = %v, %v", history, err)
	}
	if !db.TraceComplete() {
		t.Fatal("an empty store reports an incomplete trace")
	}
	if entries, _ := os.ReadDir(wd); len(entries) != 0 {
		t.Fatalf("opening an empty store wrote %d file(s)", len(entries))
	}
}

func TestNewestEnforcementLinesIsTheSinkTail(t *testing.T) {
	f := newFixture(t)
	var want []string
	for i := range 5 {
		want = append(want, enforcementLine(testNow.Add(time.Duration(i)*time.Second), i))
	}
	// The undated file is read before the dated segments beside it.
	appendFile(t, f.src.EnforcementPath, want[0]+"\n"+want[1]+"\n")
	seg := strings.TrimSuffix(f.src.EnforcementPath, ".jsonl") + "-2026-11-11.jsonl"
	appendFile(t, seg, strings.Join(want[2:], "\n")+"\n")
	f.ingest(t)
	got, err := f.db.NewestEnforcementLines(3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || string(got[0]) != want[2] || string(got[2]) != want[4] {
		t.Fatalf("tail = %q, want the last three in sink order", got)
	}
	if all, _ := f.db.NewestEnforcementLines(50); len(all) != 5 || string(all[0]) != want[0] {
		t.Fatalf("whole tail = %q", all)
	}
	if none, err := f.db.NewestEnforcementLines(0); err != nil || none != nil {
		t.Fatalf("zero lines = %q, %v", none, err)
	}
	if _, err := os.Stat(seg); err != nil {
		t.Fatal(err)
	}
}

// One session's selected lines are those a read of all its lines keeps, whole
// and in the same order, and a row that cannot be read is not hidden.
func TestTraceLinesWhereMatchesTheWholeRead(t *testing.T) {
	f := newFixture(t)
	var lines strings.Builder
	for i := range 60 {
		stage := []string{"hook.in", "tool"}[i%2]
		fmt.Fprintf(&lines, `{"ts":%q,"pid":1,"proc":"openbox","provider":"codex","session_id":"s%d","stage":%q,"outcome":"ok","detail":{"stdin":%s}}`+"\n",
			testNow.Add(-time.Duration(i/3)*time.Second).Format(time.RFC3339Nano), i%2+i%3, stage, bigString(fmt.Sprint("body ", i)))
	}
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"), lines.String())
	f.ingest(t)
	keep := func(line []byte) bool { return strings.Contains(string(line), `"hook.in"`) }
	all, err := f.db.TraceLines("", time.Time{}, "s2")
	if err != nil {
		t.Fatal(err)
	}
	want := slices.DeleteFunc(slices.Clone(all), func(line []byte) bool { return !keep(line) })
	got, err := f.db.TraceLinesWhere("s2", keep)
	if err != nil || len(want) == 0 || len(want) == len(all) {
		t.Fatalf("%d of %d lines, %v", len(want), len(all), err)
	}
	if !slices.EqualFunc(got, want, slices.Equal[[]byte]) {
		t.Fatalf("selected %d lines, want %d", len(got), len(want))
	}
	if _, err := f.db.sql.Exec(`UPDATE trace SET line = x'00' WHERE rowid = (SELECT MIN(rowid) FROM trace WHERE session_id = 's2')`); err != nil {
		t.Fatal(err)
	}
	broken, err := f.db.TraceLinesWhere("s2", keep)
	if err != nil || !slices.ContainsFunc(broken, func(line []byte) bool { return len(line) == 0 }) {
		t.Fatalf("an unreadable row was hidden: %v", err)
	}
}
