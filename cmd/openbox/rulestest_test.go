package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const replayRuleID = "don-t-change-example-backend"

// replayFixture is a repository with one exact rule (no changes under
// example-backend), a fixed replay clock and an empty trace directory.
type replayFixture struct {
	t        *testing.T
	root     string
	home     string
	other    string
	now      time.Time
	ruleUID  string
	recs     []trace.Record
	nextCall int
}

func newReplayFixture(t *testing.T) *replayFixture {
	t.Helper()
	rulesFixture(t)
	root := plainDir(t, "repo")
	t.Chdir(root)
	t.Setenv(trace.EnvDir, t.TempDir())
	now := time.Now().UTC().Truncate(time.Minute)
	prev := replayNow
	t.Cleanup(func() { replayNow = prev })
	replayNow = func() time.Time { return now }
	prevJudge := replayJudgeFor
	t.Cleanup(func() { replayJudgeFor = prevJudge })
	replayJudgeFor = func(string) lms.ActionJudge { return nil }
	for _, f := range []string{"example-backend/src/app.ts", "README.md"} {
		p := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("a\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json"); code != exitOK {
		t.Fatalf("set: %d %s", code, errs)
	}
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	f := &replayFixture{t: t, root: root, home: home, other: plainDir(t, "other"), now: now}
	for _, r := range loadLocalRules(root, home).Pack.Rules {
		if r.Label == replayRuleID {
			f.ruleUID = r.RuleUID
		}
	}
	if f.ruleUID == "" {
		t.Fatal("the rule was not saved")
	}
	return f
}

// plainDir is a new directory whose path the trace's secret detector keeps
// as written. A test temporary directory has a random path segment the
// detector redacts as a likely secret, and a call recorded with a redacted
// path cannot be placed in a repository or replayed.
func plainDir(t *testing.T, name string) string {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "openbox-replay-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	dir := filepath.Join(base, name)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return constraints.Canonical(dir)
}

// at is the fixture's clock: two days before the replay, a minute a record.
func (f *replayFixture) at() time.Time {
	return f.now.Add(-48*time.Hour + time.Duration(len(f.recs))*time.Minute)
}

// call records one Edit of file under dir, as the hook records it, and
// returns its invocation id. input is the activity record's input state;
// captured stdin is kept only while input is "captured".
func (f *replayFixture) call(session, dir, file, input string) string {
	return f.recordCall(session, dir, "Edit", input, map[string]any{"file_path": filepath.Join(dir, file), "old_string": "a", "new_string": "b"})
}

func (f *replayFixture) recordCall(session, dir, tool, input string, args map[string]any) string {
	f.nextCall++
	inv := fmt.Sprintf("inv-%s-%d", session, f.nextCall)
	payload, _ := json.Marshal(map[string]any{"session_id": session, "cwd": dir, "hook_event_name": "PreToolUse", "tool_name": tool,
		"tool_input": args})
	var stdin any = trace.BodyWithCapture(string(payload), input == "captured")
	f.add(trace.Record{Provider: "claude-code", SessionID: session, HookInvocationID: inv, EventType: "PreToolUse",
		Stage: trace.StageHookIn, Outcome: "ok", Detail: map[string]any{"stdin": stdin}})
	f.add(trace.Record{Provider: "claude-code", SessionID: session, HookInvocationID: inv, EventType: "ToolCall", Stage: "activity.local",
		Activity: &trace.ActivityEvidence{Version: 1, Kind: "tool_call", Source: "hook", Tool: tool,
			Content: map[string]trace.ContentAvailability{"input": {State: input}}}})
	return inv
}

// held records that Catalyst denied inv at the time, under the rule.
func (f *replayFixture) held(session, inv string) {
	f.add(fxCall(f.at(), session, inv, "DENY", "", fxNoBackend))
}

// markedReal records that the developer declined the rule's hold of inv.
func (f *replayFixture) markedReal(session, inv, ref string) {
	f.add(fxAsked(f.at(), session, inv, ref, f.ruleUID))
	f.add(fxDeclined(f.at(), session, ref))
}

// private marks session private: its prompt was withheld.
func (f *replayFixture) private(session string) {
	f.add(trace.Record{Provider: "claude-code", SessionID: session, HookInvocationID: "prompt-" + session, EventType: "PromptSubmitted",
		Stage: "activity.local", Activity: &trace.ActivityEvidence{Version: 1, Kind: "prompt", Source: "hook",
			Content: map[string]trace.ContentAvailability{"prompt": {State: "not_recorded"}}}})
}

func (f *replayFixture) add(r trace.Record) {
	r.TS = f.at()
	f.recs = append(f.recs, r)
}

// ingest writes the records as the hook would and ingests them into the
// store, which a replay then only reads.
func (f *replayFixture) ingest() {
	f.t.Helper()
	for _, rec := range f.recs {
		ts := rec.TS
		(&trace.Writer{Dir: os.Getenv(trace.EnvDir), Proc: "hook", Now: func() time.Time { return ts }}).Emit(rec)
	}
	db, _, err := readindex.Refresh(f.home, indexSources(f.home), f.now)
	if err != nil {
		f.t.Fatalf("ingest: %v", err)
	}
	db.Close()
}

// busy records n ordinary edits of README.md in session s.
func (f *replayFixture) busy(s string, n int) {
	for range n {
		f.call(s, f.root, "README.md", "captured")
	}
}

func runRulesTest(t *testing.T, env map[string]string, args ...string) (string, int, string) {
	t.Helper()
	a, out, errb := testApp(env)
	code := a.run(append([]string{"rules", "test"}, args...))
	return out.String(), code, errb.String()
}

func replayJSON(t *testing.T, env map[string]string, args ...string) replayView {
	t.Helper()
	out, code, errs := runRulesTest(t, env, append(args, "--json")...)
	if code != exitOK {
		t.Fatalf("rules test exit %d: %s", code, errs)
	}
	var v replayView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	return v
}

// noVerdictWords fails on the words a replay must never print: an empty
// result is evidence about recorded history, not a clean bill.
func noVerdictWords(t *testing.T, text string) {
	t.Helper()
	for _, bad := range []string{"safe", "0 matches"} {
		if strings.Contains(strings.ToLower(text), bad) {
			t.Fatalf("the replay printed %q:\n%s", bad, text)
		}
	}
}

// With no recorded history, the replay says how little it saw and over
// which window, never that the rule is safe.
func TestRulesTestWithNoHistorySaysNotEnough(t *testing.T) {
	f := newReplayFixture(t)
	v := replayJSON(t, nil, replayRuleID)
	if v.Status != replayNotEnough || v.Replayable != 0 || v.Rule.Method != "exact" ||
		!strings.Contains(v.Message, "not enough history: 0 replayable recorded actions") {
		t.Fatalf("view = %+v", v)
	}
	if v.Window.Days != 7 || !v.Until.Equal(f.now) {
		t.Fatalf("window = %+v until %v", v.Window, v.Until)
	}
	out, code, errs := runRulesTest(t, nil, replayRuleID)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errs)
	}
	window := "Window: " + f.now.AddDate(0, 0, -6).Format(time.DateOnly) + " to " + f.now.Format(time.DateOnly) + " (7 days)"
	for _, want := range []string{window, "Replayable: 0", "Result: not enough history: 0 replayable recorded actions"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	noVerdictWords(t, out)

	// A few recorded actions are still not enough, and the count says so.
	f.busy("s1", 3)
	f.ingest()
	v = replayJSON(t, nil, replayRuleID, "--since", "3d")
	if v.Status != replayNotEnough || v.Replayable != 3 || !strings.Contains(v.Message, "3 replayable recorded actions") {
		t.Fatalf("view = %+v", v)
	}
	if v.Window.Days != 3 || v.RecordedUntil == nil {
		t.Fatalf("window = %+v, recorded until %v", v.Window, v.RecordedUntil)
	}
}

// Calls recorded while content capture was off cannot be replayed, and the
// replay says exactly that.
func TestRulesTestWithCaptureOffSaysNothingToReplay(t *testing.T) {
	f := newReplayFixture(t)
	for range 25 {
		f.call("s1", f.root, "example-backend/src/app.ts", "capture_disabled")
	}
	f.ingest()
	t.Setenv(devconfig.EnvContentCapture, "false")
	v := replayJSON(t, nil, replayRuleID)
	if v.Status != replayCaptureOff || v.Message != replayCaptureOffText || v.Replayable != 0 || v.Matched != 0 {
		t.Fatalf("view = %+v", v)
	}
	if v.Unplaced != 25 {
		t.Fatalf("capture-off calls: unplaced %d, not replayable %+v", v.Unplaced, v.NotReplayable)
	}
	out, _, _ := runRulesTest(t, nil, replayRuleID)
	if !strings.Contains(out, "Result: content capture is off, nothing to replay.") {
		t.Fatalf("text:\n%s", out)
	}
	noVerdictWords(t, out)
}

// heldHistory is a replayable history: 20 ordinary edits, three edits of
// example-backend (one held at the time), a withheld call in the same
// session, a private session that edited example-backend, and an edit of
// example-backend in another checkout.
func heldHistory(f *replayFixture) {
	f.busy("s1", 20)
	f.held("s1", f.call("s1", f.root, "example-backend/src/app.ts", "captured"))
	f.call("s1", f.root, "example-backend/src/app.ts", "captured")
	f.call("s2", f.root, "example-backend/src/app.ts", "captured")
	f.busy("s2", 1)
	f.call("s1", f.root, "example-backend/src/app.ts", "not_recorded")
	f.private("s-private")
	f.call("s-private", f.root, "example-backend/src/app.ts", "captured")
	f.call("s3", f.other, "example-backend/src/app.ts", "captured")
}

// A replay counts what the rule would have done to the replayable calls of
// this repository, and leaves out private sessions and other repositories.
func TestRulesTestCountsMatchesAndExcludesPrivateSessions(t *testing.T) {
	f := newReplayFixture(t)
	heldHistory(f)
	f.ingest()
	v := replayJSON(t, nil, replayRuleID)
	if v.Status != replayReplayed || v.Replayable != 24 || v.InScope != 3 || v.Matched != 3 || v.NotHeldThen != 2 {
		t.Fatalf("view = %+v", v)
	}
	if v.NotReplayable != (replayNotReplayable{Total: 1, Private: 1}) || v.Unplaced != 1 {
		t.Fatalf("not replayable = %+v, unplaced %d", v.NotReplayable, v.Unplaced)
	}
	day := f.now.Add(-48 * time.Hour).Format(time.DateOnly)
	if len(v.Days) != 1 || v.Days[0] != day && v.Days[0] != f.now.Add(-47*time.Hour).Format(time.DateOnly) {
		t.Fatalf("days = %v", v.Days)
	}
	if len(v.Matches) != 3 {
		t.Fatalf("matches = %+v", v.Matches)
	}
	held := 0
	for _, m := range v.Matches {
		if m.Tool != "Edit" || !strings.Contains(m.Action, "example-backend") {
			t.Fatalf("match = %+v", m)
		}
		if m.HeldThen {
			held++
		}
	}
	if held != 1 {
		t.Fatalf("held then = %d", held)
	}
	out, _, _ := runRulesTest(t, nil, replayRuleID)
	for _, want := range []string{"Replayable: 24", "Not replayable: 1 (content capture off 0, private or withheld 1, input not stored 0)",
		"would have blocked 3 of the 24 replayable actions", "2 of them nothing held at the time", "[held at the time]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	noVerdictWords(t, out)
}

// In an agent session the replay gives counts only: no recorded action, no
// diff listing and no judged sampling.
func TestRulesTestInAnAgentSessionGivesCountsOnly(t *testing.T) {
	f := newReplayFixture(t)
	heldHistory(f)
	inv := f.call("s1", f.root, "example-backend/src/app.ts", "captured")
	f.held("s1", inv)
	f.markedReal("s1", inv, "F-1")
	f.ingest()
	agent := map[string]string{"CLAUDECODE": "1"}
	v := replayJSON(t, agent, replayRuleID)
	if !v.CountsOnly || v.Matched != 4 || len(v.Matches) != 0 {
		t.Fatalf("view = %+v", v)
	}
	v = replayJSON(t, agent, replayRuleID, "--draft", "Never add a dependency without a lockfile change")
	if v.Diff == nil || !v.Diff.Compared || v.Diff.NewlyPassedCount != 4 || len(v.Diff.NewlyPassed) != 0 || len(v.Diff.NewlyHeld) != 0 ||
		v.Diff.MarkedRealPassedCount != 1 || len(v.Diff.MarkedRealPassed) != 0 {
		t.Fatalf("diff = %+v", v.Diff)
	}
	judgeAsked := false
	replayJudgeFor = func(string) lms.ActionJudge { judgeAsked = true; return nil }
	v = replayJSON(t, agent, "--draft", "New API endpoints need input validation")
	if v.Rule.Method != "judged" || v.Judged == nil || v.Judged.Sampled != 0 || judgeAsked ||
		!strings.Contains(v.Judged.Note, "not sampled in an agent session") {
		t.Fatalf("judged = %+v (judge asked %v)", v.Judged, judgeAsked)
	}
	out, _, _ := runRulesTest(t, agent, replayRuleID)
	if strings.Contains(out, "example-backend/src") || !strings.Contains(out, "Counts only") {
		t.Fatalf("agent text:\n%s", out)
	}
}

// fileSnapshot is every file under dir, by path, with its bytes.
func fileSnapshot(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	snap := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(p)
		snap[p] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// changedFiles lists the files that differ between two snapshots.
func changedFiles(a, b map[string][]byte) []string {
	var out []string
	for k, v := range a {
		if w, ok := b[k]; !ok || !bytes.Equal(v, w) {
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// A replay is a pure read: the trace, the store, the measured state and the
// environment are the same after it as before.
func TestRulesTestWritesNothing(t *testing.T) {
	f := newReplayFixture(t)
	heldHistory(f)
	f.markedReal("s1", f.call("s1", f.root, "example-backend/src/app.ts", "captured"), "F-1")
	f.ingest()
	earnedPath := filepath.Join(store.Dir(f.home), earned.FileName)
	traceDir := os.Getenv(trace.EnvDir)
	earnedBefore, earnedErr := os.ReadFile(earnedPath)
	traceBefore := fileSnapshot(t, traceDir)
	storeBefore := fileSnapshot(t, filepath.Dir(readindex.Path(f.home)))
	envBefore := slices.Sorted(slices.Values(os.Environ()))

	replayJSON(t, nil, replayRuleID)
	runRulesTest(t, nil, replayRuleID)
	replayJSON(t, nil, replayRuleID, "--draft", "Never add a dependency without a lockfile change")
	replayJSON(t, map[string]string{"CLAUDECODE": "1"}, replayRuleID)

	savedJudge := replayJudgeFor
	t.Cleanup(func() { replayJudgeFor = savedJudge })
	replayJudgeFor = func(string) lms.ActionJudge { t.Fatal("history preview requested a judge"); return nil }
	a := &app{getenv: func(string) string { return "" }}
	ref := compileReference{ID: replayRuleID}
	const criterion = "Review the backend change."
	check := map[string]any{"engine": "judge", "family": "text-criterion", "criterion": criterion}
	before := fileSnapshot(t, f.root)
	draft, err := a.compileHistory(t.Context(), f.root, f.home, compileRequest{Text: criterion, Replaces: &ref}, check)
	if err != nil {
		t.Fatal(err)
	}
	rechecked, err := a.recompileHistory(t.Context(), f.root, f.home, ref, ruleCandidate{}, check)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []*replayView{draft, rechecked} {
		if v == nil || v.Judged == nil || v.Judged.Sampled != 0 || v.Judged.JudgeCalls != 0 {
			t.Fatal("history preview must leave judgment unresolved")
		}
	}
	if changed := changedFiles(before, fileSnapshot(t, f.root)); len(changed) > 0 {
		t.Fatalf("preview mutated repository: %v", changed)
	}
	earnedAfter, earnedAfterErr := os.ReadFile(earnedPath)
	if !bytes.Equal(earnedBefore, earnedAfter) || errors.Is(earnedErr, fs.ErrNotExist) != errors.Is(earnedAfterErr, fs.ErrNotExist) {
		t.Fatal("a replay changed earned.json")
	}
	if changed := changedFiles(traceBefore, fileSnapshot(t, traceDir)); len(changed) > 0 {
		t.Fatalf("a replay wrote to the trace: %v", changed)
	}
	// The database file is untouched. A read of a WAL-mode database with no
	// other connection open has SQLite create its write-ahead log, empty, and
	// the log's shared-memory index; those hold no data.
	storeAfter := fileSnapshot(t, filepath.Dir(readindex.Path(f.home)))
	for _, p := range changedFiles(storeBefore, storeAfter) {
		switch {
		case strings.HasSuffix(p, "-shm"):
		case strings.HasSuffix(p, "-wal") && len(storeAfter[p]) == 0:
		default:
			t.Fatalf("a replay changed the local store: %s", p)
		}
	}
	if !slices.Equal(envBefore, slices.Sorted(slices.Values(os.Environ()))) {
		t.Fatal("a replay changed the environment")
	}
}

// frontendCompiler compiles every sentence to a check on example-fe only.
func frontendCompiler(*app, string) celcheck.Proposer {
	return func(context.Context, string, []string, []celcheck.Feedback) (celcheck.Proposal, error) {
		return celcheck.Proposal{
			Nodes:       []celcheck.Node{{Op: "call", Call: "changed", Args: []string{"example-fe/**"}}},
			Explanation: "Blocks changes to example-fe/**.",
			Examples: []celcheck.Example{{Action: "Edit example-fe/src/app.tsx", Expect: celcheck.ExpectBlock},
				{Action: "Edit README.md", Expect: celcheck.ExpectAllow}},
		}, nil
	}
}

// A recompile whose check would let through an action the developer marked
// real for the rule is refused, naming the action; the replay of the same
// edit lists it.
func TestRecompileRefusesToPassAnActionMarkedReal(t *testing.T) {
	f := newReplayFixture(t)
	heldHistory(f)
	markedAt := f.at()
	inv := f.call("s1", f.root, "example-backend/src/app.ts", "captured")
	f.held("s1", inv)
	f.markedReal("s1", inv, "F-1")
	f.ingest()

	v := replayJSON(t, nil, replayRuleID, "--draft", "Never add a dependency without a lockfile change")
	d := v.Diff
	if d == nil || d.MarkedReal != 1 || d.MarkedRealChecked != 1 || d.MarkedRealPassedCount != 1 || len(d.MarkedRealPassed) != 1 || d.Evidence != "" ||
		d.NewlyPassedCount != 4 || !d.MarkedRealPassed[0].MarkedReal {
		t.Fatalf("diff = %+v", d)
	}
	out, _, _ := runRulesTest(t, nil, replayRuleID, "--draft", "Never add a dependency without a lockfile change")
	if !strings.Contains(out, "The change lets through 1 of the 1 actions you marked real for this rule") {
		t.Fatalf("text:\n%s", out)
	}

	rulesCompiler = frontendCompiler
	_, code, errs := runRulesJSON(t, `{"rule": {"id": "`+replayRuleID+`"}}`, "compile", "--json")
	if code == exitOK || !strings.Contains(errs, "would let through 1 action you marked real for rule "+replayRuleID) ||
		!strings.Contains(errs, "the Edit call on "+markedAt.Format("2006-01-02 15:04 UTC")+" (claude-code)") {
		t.Fatalf("recompile = %d %s", code, errs)
	}
	if strings.Contains(errs, "example-backend/src") {
		t.Fatalf("the refusal shows recorded content: %s", errs)
	}
}

// With no action marked real for the rule, a recompile preview says there
// is no recorded evidence, and does not report the replacement as checked.
func TestRecompileWithNoMarkedActionSaysNoEvidence(t *testing.T) {
	f := newReplayFixture(t)
	heldHistory(f)
	f.ingest()
	rulesCompiler = frontendCompiler
	v, code, errs := runRulesJSON(t, `{"rule": {"id": "`+replayRuleID+`"}}`, "compile", "--json")
	if code != exitOK {
		t.Fatalf("recompile = %d %s", code, errs)
	}
	raw, _ := json.Marshal(v["history"])
	var h replayView
	if err := json.Unmarshal(raw, &h); err != nil || h.Diff == nil {
		t.Fatalf("history = %s (%v)", raw, err)
	}
	if h.Diff.Evidence != replayNoEvidenceText || h.Diff.MarkedReal != 0 || h.Diff.MarkedRealChecked != 0 || len(h.Diff.MarkedRealPassed) != 0 {
		t.Fatalf("diff = %+v", h.Diff)
	}
	if !h.Diff.Compared || h.Diff.NewlyPassedCount != 3 {
		t.Fatalf("diff = %+v", h.Diff)
	}
	out, _, _ := runRulesTest(t, nil, replayRuleID, "--draft", "Never add a dependency without a lockfile change")
	if !strings.Contains(out, "Actions you marked real for this rule: no recorded evidence for this rule.") || strings.Contains(out, "none let through") {
		t.Fatalf("text:\n%s", out)
	}
}

// offlineJudge is a judge that cannot decide anything.
type offlineJudge struct{ asked *int }

func (j offlineJudge) JudgeAction(context.Context, lms.Session, lms.AdjudicationInput) (lms.ActionJudgment, error) {
	*j.asked++
	return lms.ActionJudgment{}, errors.New("judge offline")
}

// A judged rule is replayed on a capped sample, and the replay says how many
// were sampled and that each cost a judge call.
func TestRulesTestSamplesAJudgedRule(t *testing.T) {
	f := newReplayFixture(t)
	f.busy("s1", 25)
	f.ingest()
	var asked int
	replayJudgeFor = func(string) lms.ActionJudge { return offlineJudge{&asked} }
	v := replayJSON(t, nil, "--draft", "New API endpoints need input validation")
	if v.Judged == nil || v.Judged.Cap != replayJudgedSample || v.Judged.Sampled != replayJudgedSample || v.Judged.JudgeCalls != replayJudgedSample ||
		!strings.Contains(v.Judged.Note, "each sampled action cost one judge call") {
		t.Fatalf("judged = %+v", v.Judged)
	}
	if v.Matched != 0 || v.Judged.Undecided != replayJudgedSample {
		t.Fatalf("an undecided judge call counted as a match: %+v", v)
	}
	if asked == 0 {
		t.Fatal("the judge was not asked")
	}
}

func TestRulesTestChangesScopeSkipsRecordedReads(t *testing.T) {
	f := newReplayFixture(t)
	const text = "Never edit files under gen"
	if _, code, errs := runRulesJSON(t, `{"text":"Never edit files under gen"}`, "set", "--json"); code != exitOK {
		t.Fatalf("set: %s", errs)
	}
	lr := loadLocalRules(f.root, f.home)
	i := slices.IndexFunc(lr.Pack.Rules, func(r orgconstraints.Rule) bool { return r.Instruction == text })
	if i < 0 {
		t.Fatal("missing rule")
	}
	r := lr.Pack.Rules[i]
	t.Cleanup(approvalsigtest.Use())
	approvalsigtest.Confirmed(t, false)
	if err := rulechoice.Put(t.Context(), f.home, rulechoice.Choice{Source: lr.sourceFile(r), Rule: ruleclass.RuleID("repo", r.Label), TextHash: ruleclass.TextHash(text), Setting: rulechoice.Setting{Mode: "enforcement", Scope: "changes"}}); err != nil {
		t.Fatal(err)
	}
	f.recordCall("s1", f.root, "Read", "captured", map[string]any{"file_path": filepath.Join(f.root, "README.md")})
	f.call("s1", f.root, "README.md", "captured")
	f.ingest()
	var asked int
	replayJudgeFor = func(string) lms.ActionJudge { return offlineJudge{&asked} }
	v := replayJSON(t, nil, r.RuleUID)
	if v.Replayable != 2 || v.InScope != 1 || v.Judged == nil || v.Judged.Sampled != 1 {
		t.Fatalf("replayed=%d in scope=%d judged=%+v", v.Replayable, v.InScope, v.Judged)
	}
}

// judgedCompiler compiles every sentence to a judged check.
func judgedCompiler(*app, string) celcheck.Proposer {
	return func(context.Context, string, []string, []celcheck.Feedback) (celcheck.Proposal, error) {
		return celcheck.Proposal{CannotExpress: true, Explanation: "The on-device model judges each change against this rule."}, nil
	}
}

// A judged replacement that cannot be checked against an action marked real
// (the judge is unavailable) is refused, not reported as checked.
func TestRecompileRefusesAnUncheckedJudgedReplacement(t *testing.T) {
	f := newReplayFixture(t)
	heldHistory(f)
	inv := f.call("s1", f.root, "example-backend/src/app.ts", "captured")
	f.held("s1", inv)
	f.markedReal("s1", inv, "F-1")
	f.ingest()
	rulesCompiler = judgedCompiler
	replayJudgeFor = func(string) lms.ActionJudge { t.Fatal("recompile preview requested a live judge"); return nil }
	_, code, errs := runRulesJSON(t, `{"rule": {"id": "`+replayRuleID+`"}}`, "compile", "--json")
	if code == exitOK || !strings.Contains(errs, "could not be checked against 1 action you marked real for rule "+replayRuleID) {
		t.Fatalf("recompile = %d %s", code, errs)
	}
}

func TestReplayDecisionDiffSkipsUnknownOutcomes(t *testing.T) {
	rule := draftRule("protect file", nil, map[string]any{"engine": "cel", "input_version": 1, "expr": "true"})
	req := replayRequest{rule: rule, replaces: &rule}
	held := hookflow.ReplayResult{Applies: true, Matched: true}
	unknown := hookflow.ReplayResult{Applies: true, Undecided: true}
	calls := []replayedCall{{old: &unknown, result: held}, {old: &held, result: unknown}, {result: held}}
	d := replayDecisionDiff(t.Context(), req, calls)
	var out bytes.Buffer
	printReplay(&out, &replayView{Diff: d, Replayable: len(calls)})
	if d.Compared || d.DecisionsCompared != 0 || d.DecisionsSkipped != 3 || !strings.Contains(out.String(), "comparison unavailable") || strings.Contains(out.String(), "Newly held") || strings.Contains(out.String(), "Newly passed") {
		t.Fatalf("unknown decisions: %+v, %s", d, out.String())
	}
	if summary := scopePreviewSummary(&replayView{Diff: d, Replayable: len(calls)}); !strings.Contains(summary, "comparison unavailable") || strings.Contains(summary, "newly held") {
		t.Fatal(summary)
	}
	calls = append(calls, replayedCall{old: &held}, replayedCall{old: &held, result: held})
	d = replayDecisionDiff(t.Context(), req, calls)
	out.Reset()
	printReplay(&out, &replayView{Diff: d, Replayable: len(calls)})
	if !d.Compared || d.DecisionsCompared != 2 || d.DecisionsSkipped != 3 || d.NewlyHeldCount != 0 || d.NewlyPassedCount != 1 || !strings.Contains(out.String(), "2 compared, 3 skipped") || !strings.Contains(out.String(), "Newly passed: 1") {
		t.Fatalf("partial decisions: %+v, %s", d, out.String())
	}
	if summary := scopePreviewSummary(&replayView{Diff: d, Replayable: len(calls)}); !strings.Contains(summary, "2 compared, 3 skipped") || !strings.Contains(summary, "1 newly passed") {
		t.Fatal(summary)
	}
}
