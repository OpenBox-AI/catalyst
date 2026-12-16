package muse

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// reconcileEnv is one scratch sessions root and spool, and the findings a pass
// emitted.
type reconcileEnv struct {
	t     *testing.T
	root  string
	spool string
	sid   string
	recs  []trace.Record
}

var reconcileNow = time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

func newReconcileEnv(t *testing.T) *reconcileEnv {
	t.Helper()
	return &reconcileEnv{t: t, root: t.TempDir(), spool: t.TempDir(), sid: "sid-1"}
}

func (e *reconcileEnv) logPath(sub string) string {
	p := filepath.Join(e.root, "2026", "09", "30", e.sid)
	if sub != "" {
		p = filepath.Join(p, "subagent", sub)
	}
	return filepath.Join(p, sessionLogName)
}

func (e *reconcileEnv) run(cutoff time.Time) Result {
	e.t.Helper()
	e.recs = nil
	return Reconciler{
		LogRoot: e.root, SpoolDir: e.spool,
		Now:  func() time.Time { return reconcileNow },
		Emit: func(r trace.Record) { e.recs = append(e.recs, r) },
	}.Run(e.sid, "run-1", cutoff, time.Now().Add(time.Minute))
}

func (e *reconcileEnv) gaps() []trace.Record {
	var out []trace.Record
	for _, r := range e.recs {
		if r.Stage == trace.StageEvidenceGap {
			out = append(out, r)
		}
	}
	return out
}

func (e *reconcileEnv) gate(tool, id string) {
	e.t.Helper()
	if err := RecordGateCall(e.spool, e.sid, tool, id); err != nil {
		e.t.Fatal(err)
	}
}

func TestReconcileExactJoinOnToolUseID(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""),
		intentLine(1, "Bash", "tu-gated", t0, `{}`)+intentLine(2, "Write", "tu-ungated", t1, `{}`))
	e.gate("Bash", "tu-gated")
	// A gate record for another tool under the ungated id's name must not match:
	// the join is on the id, not on counts.
	e.gate("Write", "tu-other")

	res := e.run(cutoffAfterAll)
	if res.Intents != 2 || res.Gaps != 1 || res.Disabled {
		t.Fatalf("result = %+v", res)
	}
	g := e.gaps()
	if len(g) != 1 {
		t.Fatalf("%d findings", len(g))
	}
	d := g[0].Detail
	if g[0].Provider != "muse" || g[0].SessionID != "sid-1" || g[0].RunID != "run-1" ||
		d["provider"] != "muse" || d["session_id"] != "sid-1" || d["run_id"] != "run-1" ||
		d["tool_name"] != "Write" || d["tool_use_id"] != "tu-ungated" || d["reason"] != "no_gate_record" {
		t.Errorf("finding = %+v", g[0])
	}
}

func TestReconcileLooseJoinCountsByToolOrdinal(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""),
		intentLine(1, "Write", "", t0, `{}`)+intentLine(2, "Write", "", t1, `{}`)+
			intentLine(3, "Bash", "", t1, `{}`)+intentLine(4, "Write", "", t2, `{}`))
	e.gate("Write", "")
	e.gate("Write", "")
	e.gate("Bash", "")

	res := e.run(cutoffAfterAll)
	if res.Intents != 4 || res.Gaps != 1 {
		t.Fatalf("result = %+v", res)
	}
	g := e.gaps()
	if len(g) != 1 || g[0].Detail["tool_name"] != "Write" {
		t.Fatalf("findings = %+v", g)
	}
	if _, has := g[0].Detail["tool_use_id"]; has {
		t.Error("a loose finding names a tool_use_id it does not have")
	}
}

func TestReconcileLooseOrdinalsSurviveAcrossPasses(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Write", "", t0, `{}`))
	e.gate("Write", "")
	if res := e.run(cutoffAfterAll); res.Gaps != 0 {
		t.Fatalf("first pass: %+v", res)
	}
	// The second call was never gated: one intent, still one gate record.
	appendLog(t, e.logPath(""), intentLine(2, "Write", "", t1, `{}`))
	if res := e.run(cutoffAfterAll); res.Intents != 1 || res.Gaps != 1 {
		t.Fatalf("second pass: %+v", res)
	}
}

func TestReconcileSecondPassFindsNothingNew(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Write", "tu-1", t0, `{}`))
	if res := e.run(cutoffAfterAll); res.Gaps != 1 {
		t.Fatalf("first pass: %+v", res)
	}
	res := e.run(cutoffAfterAll)
	if res.Intents != 0 || res.Gaps != 0 || len(e.gaps()) != 0 || len(e.recs) != 0 {
		t.Fatalf("second pass repeated itself: %+v, %d records", res, len(e.recs))
	}
}

func TestReconcileLeavesIntentsNewerThanTheTrigger(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Bash", "tu-1", t0, `{}`)+intentLine(2, "Bash", "tu-2", t2, `{}`))
	e.gate("Bash", "tu-1")
	cutoff, _ := time.Parse(time.RFC3339Nano, t1)

	if res := e.run(cutoff); res.Intents != 1 || res.Gaps != 0 {
		t.Fatalf("pass before the newer intent: %+v", res)
	}
	// The hook for tu-2 may still have been running; once a later trigger has
	// passed it without a record, it is a gap.
	if res := e.run(cutoffAfterAll); res.Intents != 1 || res.Gaps != 1 {
		t.Fatalf("pass after: %+v", res)
	}
}

// A started record whose call id and tool name lie past the line cap cannot be
// joined, which is no reason to say nothing: it is surfaced as a finding.
func TestReconcileSurfacesAnOversizeIntentItCannotJoin(t *testing.T) {
	e := newReconcileEnv(t)
	huge := strings.Repeat("x", maxLineBytes+1<<20)
	line := `{"schema_version":1,"record_type":"event","payload_type":"tool_batch.effect.started","recorded_at":` +
		fmt.Sprint(mustParse(t0).UnixMicro()) + `,"payload":{"content":"` + huge + `"}}` + "\n"
	writeLog(t, e.logPath(""), line)
	res := e.run(cutoffAfterAll)
	gaps := e.gaps()
	if res.Gaps != 1 || len(gaps) != 1 || gaps[0].Outcome != reasonUnjoinable {
		t.Fatalf("res=%+v gaps=%+v", res, gaps)
	}
	if res := e.run(cutoffAfterAll); res.Gaps != 0 {
		t.Fatalf("the line was reported twice: %+v", res)
	}
}

// A log that is replaced and read afresh starts its join over: the old file's
// intents are not still counted against the gate records.
func TestReconcileRotatedLogStartsItsJoinOver(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Bash", "", t0, `{}`)+intentLine(2, "Bash", "", t1, `{}`))
	e.gate("Bash", "")
	e.gate("Bash", "")
	if res := e.run(cutoffAfterAll); res.Intents != 2 || res.Gaps != 0 {
		t.Fatalf("first pass: %+v", res)
	}

	// Shorter than the recorded offset: read from the top, one intent, and
	// its gate record is among those already on the ledger.
	writeLog(t, e.logPath(""), intentLine(1, "Bash", "", t0, `{}`))
	if res := e.run(cutoffAfterAll); res.Intents != 1 || res.Gaps != 0 {
		t.Fatalf("after rotation: %+v", res)
	}
}

func TestReconcileRespectsItsDeadline(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Write", "tu-1", t0, `{}`))
	res := Reconciler{LogRoot: e.root, SpoolDir: e.spool, Now: func() time.Time { return reconcileNow }}.
		Run(e.sid, "run-1", cutoffAfterAll, time.Now().Add(-time.Second))
	if res.Intents != 0 {
		t.Fatalf("a pass past its deadline reconciled %d intents", res.Intents)
	}
	if res := e.run(cutoffAfterAll); res.Gaps != 1 {
		t.Fatalf("the intent was lost by the late pass: %+v", res)
	}
}

func TestReconcileNoLogIsQuiet(t *testing.T) {
	e := newReconcileEnv(t)
	res := e.run(cutoffAfterAll)
	if !res.NoLog || res.Errors != 0 || res.Disabled || len(e.recs) != 0 {
		t.Fatalf("result = %+v, %d records", res, len(e.recs))
	}
	if entries, _ := os.ReadDir(e.spool); len(entries) != 0 {
		t.Errorf("a session with no log left state behind: %v", entries)
	}
}

func TestReconcileCoversSubagentLogs(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Bash", "tu-main", t0, `{}`))
	writeLog(t, e.logPath("sub-a"), intentLine(1, "Write", "tu-sub-gated", t0, `{}`)+intentLine(2, "Write", "tu-sub-ungated", t1, `{}`))
	e.gate("Bash", "tu-main")
	// The subagent's hooks may carry its own session id.
	if err := RecordGateCall(e.spool, "sub-a", "Write", "tu-sub-gated"); err != nil {
		t.Fatal(err)
	}
	res := e.run(cutoffAfterAll)
	if res.Intents != 3 || res.Gaps != 1 {
		t.Fatalf("result = %+v", res)
	}
	if g := e.gaps(); len(g) != 1 || g[0].Detail["tool_use_id"] != "tu-sub-ungated" || g[0].SessionID != "sid-1" {
		t.Fatalf("findings = %+v", g)
	}
}

func TestReconcileStepsOverALineThatIsNotJSON(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""),
		intentLine(1, "Write", "tu-1", t0, `{}`)+"this is not json\n"+intentLine(3, "Write", "tu-3", t1, `{}`))
	res := e.run(cutoffAfterAll)
	if !res.Disabled || res.Intents != 1 || res.Gaps != 1 {
		t.Fatalf("result = %+v", res)
	}
	last := e.recs[len(e.recs)-1]
	if last.Stage != trace.StageEvidenceReconcile || last.Outcome != "disabled" {
		t.Errorf("last record = %+v", last)
	}
	// One torn line blinds one pass, not the rest of the session: the next
	// pass starts after it and still finds the gap behind it.
	res = e.run(cutoffAfterAll)
	if res.Disabled || res.Intents != 1 || res.Gaps != 1 {
		t.Fatalf("second pass = %+v", res)
	}
}

// A line outside the schema is a format change, not a torn write: the pass
// stops before it and stays there, and every later pass is unverified too.
func TestReconcileStaysDisabledOnALineOutsideTheSchema(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""),
		intentLine(1, "Write", "tu-1", t0, `{}`)+
			`{"schema_version":2,"record_type":"event","payload_type":"x.y","payload":{}}`+"\n"+
			intentLine(3, "Write", "tu-3", t1, `{}`))
	if res := e.run(cutoffAfterAll); !res.Disabled || res.Gaps != 1 {
		t.Fatalf("first pass = %+v", res)
	}
	if res := e.run(cutoffAfterAll); !res.Disabled || res.Gaps != 0 {
		t.Fatalf("second pass = %+v", res)
	}
}

// Kinds the reconciler has never heard of are the normal case in Muse's
// journal: they are skipped, the pass stays enabled, and the joins still work.
func TestReconcileSkipsUnknownKindsWithoutDisabling(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), frameHeader+
		envelopeLine(1, "runtime.user_intent.accepted", t0, `{"text":"hi"}`)+
		envelopeLine(2, "brand.new.type", t0, `{"kind":"never-seen"}`)+
		intentLine(3, "bash", "call_gated", t0, `{}`)+terminalLine(4, "bash", "call_gated", t1)+
		intentLine(5, "write_file", "call_ungated", t1, `{}`)+terminalLine(6, "write_file", "call_ungated", t2))
	e.gate("bash", "call_gated")
	res := e.run(cutoffAfterAll)
	if res.Disabled || res.Intents != 2 || res.Gaps != 1 {
		t.Fatalf("result = %+v", res)
	}
	if g := e.gaps(); len(g) != 1 || g[0].Detail["tool_use_id"] != "call_ungated" || g[0].Detail["tool_name"] != "write_file" {
		t.Fatalf("findings = %+v", g)
	}
}

func TestReconcileSwallowsAnUnreadableCursor(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Write", "tu-1", t0, `{}`))
	dir := reconcileDir(e.spool)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateStem(e.sid)+".cursor"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := e.run(cutoffAfterAll)
	if res.Errors != 1 || res.Gaps != 1 || res.Disabled {
		t.Fatalf("result = %+v", res)
	}
}

// A finding is a count of a fact about a call, never the call: the tool input
// the journal holds must not reach any record.
func TestReconcileRecordsCarryNoContent(t *testing.T) {
	e := newReconcileEnv(t)
	secret := "MARKER-" + strings.Repeat("z", 12)
	writeLog(t, e.logPath(""), intentLine(1, "Write", "tu-1", t0, `{"file_path":"/x/`+secret+`","content":"`+secret+`"}`))
	e.run(cutoffAfterAll)
	if len(e.recs) == 0 {
		t.Fatal("nothing recorded")
	}
	raw, _ := json.Marshal(e.recs)
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "tool_input") {
		t.Errorf("a record carries journal content: %s", raw)
	}
}

func TestReconcileRejectsASessionIDThatWouldEscape(t *testing.T) {
	e := newReconcileEnv(t)
	e.sid = "../escape"
	if res := e.run(cutoffAfterAll); !res.NoLog {
		t.Fatalf("result = %+v", res)
	}
	if err := RecordGateCall(e.spool, "../escape", "Bash", "x"); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(e.spool); len(entries) != 0 {
		t.Errorf("an unsafe id wrote state: %v", entries)
	}
}

func TestGateLedgerRoundTrip(t *testing.T) {
	spool := t.TempDir()
	for _, g := range []gateEntry{{"Bash", "a"}, {"Bash", "b"}, {"Write", ""}} {
		if err := RecordGateCall(spool, "s", g.ToolName, g.ToolUseID); err != nil {
			t.Fatal(err)
		}
	}
	got := loadGates(spool, "s", "missing")
	if got.byTool["Bash"] != 2 || got.byTool["Write"] != 1 || !got.ids["a"] || !got.ids["b"] || len(got.ids) != 2 {
		t.Errorf("gates = %+v", got)
	}
}

// One over-long ledger line must not end the read: every call after it would
// look ungated.
func TestGateLedgerStepsOverAnOverlongLine(t *testing.T) {
	spool := t.TempDir()
	if err := RecordGateCall(spool, "s", "Bash", "before"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(reconcileDir(spool), stateStem("s")+".gates")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"tool_name":"` + strings.Repeat("x", 200<<10) + `"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := RecordGateCall(spool, "s", "Bash", "after"); err != nil {
		t.Fatal(err)
	}
	got := loadGates(spool, "s")
	if !got.ids["before"] || !got.ids["after"] || got.byTool["Bash"] != 2 {
		t.Errorf("gates = %+v", got)
	}
}

func TestRecordGateCallBoundsWhatItWrites(t *testing.T) {
	spool := t.TempDir()
	if err := RecordGateCall(spool, "s", strings.Repeat("n", 1<<20), strings.Repeat("i", 1<<20)); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(reconcileDir(spool), stateStem("s")+".gates"))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > 4*maxFieldLen {
		t.Errorf("one ledger line is %d bytes", len(raw))
	}
}

func TestSweepStateRemovesOnlyOldFiles(t *testing.T) {
	spool := t.TempDir()
	dir := reconcileDir(spool)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old, fresh := filepath.Join(dir, "old.cursor"), filepath.Join(dir, "fresh.cursor")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * stateRetention)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	sweepState(spool, time.Now())
	if _, err := os.Stat(old); err == nil {
		t.Error("an old state file survived")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("a fresh state file was removed")
	}
}

func TestSummarizeEvidence(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	emitAt := func(at time.Time, r trace.Record) {
		(&trace.Writer{Dir: dir, Proc: "t", Now: func() time.Time { return at }}).Emit(r)
	}
	gap := func(sid string) trace.Record {
		return trace.Record{Provider: "muse", SessionID: sid, Stage: trace.StageEvidenceGap, Outcome: "no_gate_record"}
	}
	rec := func(sid, outcome string) trace.Record {
		return trace.Record{Provider: "muse", SessionID: sid, Stage: trace.StageEvidenceReconcile, Outcome: outcome}
	}

	// The caller reads the records (the CLI, from the store); the prefilter
	// it may apply keeps every record the summary counts.
	summarize := func() EvidenceSummary {
		t.Helper()
		recs, _, err := trace.ReadFiltered(dir, EvidencePrefilter, nil)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return SummarizeEvidence(recs, now)
	}

	if empty := summarize(); empty != (EvidenceSummary{}) {
		t.Fatalf("no records = %+v", empty)
	}

	emitAt(now.Add(-10*24*time.Hour), gap("old"))
	emitAt(now.Add(-2*time.Hour), gap("a"))
	emitAt(now.Add(-time.Hour), gap("a"))
	emitAt(now.Add(-time.Hour), trace.Record{Provider: "codex", SessionID: "x", Stage: trace.StageEvidenceGap})
	emitAt(now.Add(-time.Hour), rec("a", "ok"))
	emitAt(now.Add(-time.Hour), trace.Record{Provider: "muse", SessionID: "a", Stage: trace.StageHookIn, Outcome: "disabled"})
	if sum := summarize(); sum.Gaps != 2 || sum.Unverified {
		t.Fatalf("summary = %+v", sum)
	}
	if !EvidenceWindowStart(now).Equal(now.Add(-evidenceWindow)) {
		t.Fatal("the window a reader bounds by is not the one counted")
	}

	emitAt(now.Add(-30*time.Minute), rec("b", "disabled"))
	if sum := summarize(); !sum.Unverified {
		t.Error("a disabled pass was not reported as unverified")
	}
	emitAt(now.Add(-10*time.Minute), rec("b", "ok"))
	if sum := summarize(); sum.Unverified {
		t.Error("a later clean pass did not clear unverified")
	}
	// A session whose pass disabled itself may never get another one (an echo
	// probe, a session run under an older build); a later clean pass of any
	// other session still proves the journal reads now.
	emitAt(now.Add(-8*time.Minute), rec("c", "disabled"))
	emitAt(now.Add(-5*time.Minute), rec("d", "ok"))
	if sum := summarize(); sum.Unverified {
		t.Error("an old disabled session kept unverified after another session's clean pass")
	}
	// Records of another stage handed in unfiltered are ignored too.
	all, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sum := SummarizeEvidence(all, now); sum.Gaps != 2 || sum.Unverified {
		t.Fatalf("unfiltered summary = %+v", sum)
	}
}

func TestReconcileJournalWithoutIdsJoinsHooksThatCarryThem(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Bash", "", t0, `{}`)+intentLine(2, "Bash", "", t1, `{}`)+intentLine(3, "Bash", "", t2, `{}`))
	e.gate("Bash", "toolu-1")
	e.gate("Bash", "toolu-2")
	if res := e.run(cutoffAfterAll); res.Intents != 3 || res.Gaps != 1 {
		t.Fatalf("result = %+v", res)
	}
}

func TestReconcileExactMatchesDoNotHideAnIdLessGap(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Write", "tu-a", t0, `{}`)+intentLine(2, "Write", "", t1, `{}`))
	e.gate("Write", "tu-a")
	if res := e.run(cutoffAfterAll); res.Intents != 2 || res.Gaps != 1 {
		t.Fatalf("the gate record the exact join used was counted again: %+v", res)
	}
}

func TestReconcileFailedCursorSaveDoesNotDuplicate(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Write", "tu-1", t0, `{}`))
	cursor := filepath.Join(reconcileDir(e.spool), stateStem(e.sid)+".cursor")
	if err := os.MkdirAll(cursor, 0o700); err != nil { // a directory where the file goes: no load, no save
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		res := e.run(cutoffAfterAll)
		if res.Errors == 0 || len(e.gaps()) != 0 {
			t.Fatalf("pass %d with an unkeepable cursor reported %d findings, %+v", i, len(e.gaps()), res)
		}
	}
	if err := os.RemoveAll(cursor); err != nil {
		t.Fatal(err)
	}
	if res := e.run(cutoffAfterAll); res.Gaps != 1 || len(e.gaps()) != 1 {
		t.Fatalf("once the cursor can be kept the intent reports exactly once: %+v", res)
	}
	if res := e.run(cutoffAfterAll); res.Intents != 0 || len(e.gaps()) != 0 {
		t.Fatalf("repeat: %+v", res)
	}
}

func TestReconcileSkipsAPassWhileAnotherHoldsTheSession(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Write", "tu-1", t0, `{}`))
	if err := os.MkdirAll(reconcileDir(e.spool), 0o700); err != nil {
		t.Fatal(err)
	}
	held := flock.New(filepath.Join(reconcileDir(e.spool), stateStem(e.sid)+".lock"))
	if ok, err := held.TryLock(); !ok || err != nil {
		t.Fatalf("test lock: %v %v", ok, err)
	}
	res := e.run(cutoffAfterAll)
	if !res.Skipped || res.Intents != 0 || len(e.recs) != 0 {
		t.Fatalf("held pass = %+v, %d records", res, len(e.recs))
	}
	_ = held.Unlock()
	if res := e.run(cutoffAfterAll); res.Skipped || res.Gaps != 1 {
		t.Fatalf("after release = %+v", res)
	}
}

func TestSweepStateKeepsAHeldLock(t *testing.T) {
	spool := t.TempDir()
	dir := reconcileDir(spool)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	held, idle := filepath.Join(dir, "held.lock"), filepath.Join(dir, "idle.lock")
	past := time.Now().Add(-2 * stateRetention)
	for _, p := range []string{held, idle} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
	}
	l := flock.New(held)
	if ok, err := l.TryLock(); err != nil || !ok {
		t.Fatalf("lock: %v %v", ok, err)
	}
	defer l.Unlock()

	sweepState(spool, time.Now())
	if _, err := os.Stat(held); err != nil {
		t.Error("a lock a pass holds was swept")
	}
	if _, err := os.Stat(idle); err == nil {
		t.Error("an idle old lock survived")
	}
}

func TestSweepStateReachesOldFilesBehindFreshOnes(t *testing.T) {
	spool := t.TempDir()
	dir := reconcileDir(spool)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxSweep+50; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("a-fresh-%04d.gates", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := filepath.Join(dir, "z-old.gates")
	if err := os.WriteFile(old, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-2 * stateRetention)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	sweepState(spool, time.Now())
	if _, err := os.Stat(old); err == nil {
		t.Error("an old file behind a long run of fresh ones was never reached")
	}
}

func TestRecordGateCallSurvivesAnUnwritableSpool(t *testing.T) {
	base := t.TempDir()
	blocker := filepath.Join(base, "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RecordGateCall(filepath.Join(blocker, "spool"), "s", "Bash", "a"); err == nil {
		t.Error("an unwritable spool reported success")
	}
}

func TestRecordGateCallConcurrentAppendsAreAllKept(t *testing.T) {
	spool := t.TempDir()
	const n = 64
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := RecordGateCall(spool, "s", "Bash", fmt.Sprintf("tu-%d", i)); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if g := loadGates(spool, "s"); g.byTool["Bash"] != n || len(g.ids) != n {
		t.Fatalf("ledger holds %d entries, %d ids; want %d", g.byTool["Bash"], len(g.ids), n)
	}
}

// ageLockFile makes path look old to a sweep whose clock reads now.
func ageLockFile(t *testing.T, path string, now time.Time) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Age against the caller's sweep clock (reconcileNow for the pinned
	// reconciler), not a fixed wall clock, so the age never drifts with time.
	past := now.Add(-2 * stateRetention)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
}

// A sweep that lands while a pass is acquiring its session lock must not unlink
// the file: the pass would lock an inode no later pass can see.
func TestSweepDuringAcquisitionKeepsTheSessionLockFile(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Write", "tu-1", t0, `{}`))
	dir := reconcileDir(e.spool)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, stateStem(e.sid)+".lock")
	ageLockFile(t, path, time.Now())
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	beforeSessionLock = func() { sweepState(e.spool, time.Now()) }
	t.Cleanup(func() { beforeSessionLock = func() {} })

	res := e.run(cutoffAfterAll)
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("session lock file was replaced under an acquiring pass (stat err %v)", err)
	}
	if res.Skipped || res.Gaps != 1 {
		t.Fatalf("pass = %+v", res)
	}
}

func TestPassSweepsOldIdleLocksAfterReleasingTheSweepLock(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Write", "tu-1", t0, `{}`))
	dir := reconcileDir(e.spool)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	idle := filepath.Join(dir, "idle.lock")
	ageLockFile(t, idle, reconcileNow)
	e.run(cutoffAfterAll)
	if _, err := os.Stat(idle); err == nil {
		t.Error("a pass's own sweep could not remove an idle old lock")
	}
}

func TestPassIsSkippedWhileTheSweeperHoldsTheDirectory(t *testing.T) {
	e := newReconcileEnv(t)
	writeLog(t, e.logPath(""), intentLine(1, "Write", "tu-1", t0, `{}`))
	if err := os.MkdirAll(reconcileDir(e.spool), 0o700); err != nil {
		t.Fatal(err)
	}
	sw := flock.New(filepath.Join(reconcileDir(e.spool), sweepLockName))
	if ok, err := sw.TryLock(); !ok || err != nil {
		t.Fatalf("sweep lock: %v %v", ok, err)
	}
	if res := e.run(cutoffAfterAll); !res.Skipped {
		t.Fatalf("pass ran beside the sweeper: %+v", res)
	}
	_ = sw.Unlock()
	if res := e.run(cutoffAfterAll); res.Skipped || res.Gaps != 1 {
		t.Fatalf("after release = %+v", res)
	}
}
