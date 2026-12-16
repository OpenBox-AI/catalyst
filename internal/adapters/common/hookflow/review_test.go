package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineReviewScopesAndPartialOutput(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprint(partial), func(t *testing.T) {
			_, scope := driftSession(t, "timeline-review", devconfig.LocalActionBlock)
			read := timelineTrace(t)
			flagRun(t, scope, constraints.FlaggedChange{Path: "private/file.go", Kind: "intent_drift", Reason: "private reason"})
			a := NewTraceActivity(scope.Provider, "Stop").WithScope(scope)
			var out io.Writer = &bytes.Buffer{}
			if partial {
				out = timelineShortWriter{}
			}
			ctx := WithTraceActivity(context.Background(), a)
			if !EndOfRunReview(ctx, log.New(io.Discard, "", 0), out, StopEvent{Scope: scope, Hook: "Stop", CaptureContent: false}) {
				t.Fatal("review output changed")
			}
			rows := reviewRecords(read(), "activity.review")
			if len(rows) != 1 {
				t.Fatalf("review evidence: %d", len(rows))
			}
			r := rows[0]
			if r.SessionRef != a.SessionRef || r.HookInvocationID != a.InvocationID || (r.Activity.Governance.WriteState == "complete") == partial {
				t.Fatal("lost review application evidence")
			}
			b, _ := json.Marshal(r)
			if strings.Contains(string(b), "private/") || strings.Contains(string(b), "private reason") || r.Activity.Content["files"].State != "capture_disabled" {
				t.Fatal("review content escaped capture")
			}
		})
	}
}

// stopHook runs the end-of-run review for one Stop (or SubagentStop).
func stopHook(t *testing.T, scope constraints.Scope, hook string, active bool, msg string, capture bool) (bool, string) {
	t.Helper()
	return stopEvent(t, StopEvent{Scope: scope, Hook: hook, StopHookActive: active, LastAssistantMessage: msg, CaptureContent: capture})
}

func stopEvent(t *testing.T, ev StopEvent) (bool, string) {
	t.Helper()
	var out bytes.Buffer
	wrote := EndOfRunReview(context.Background(), log.New(io.Discard, "", 0), &out, ev)
	return wrote, out.String()
}

// startRun starts a new run at start, as the developer's prompt does.
func startRun(t *testing.T, scope constraints.Scope, start time.Time) {
	t.Helper()
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.Run = constraints.Run{StartedAt: start}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// blockReason parses a Stop block line and returns its reason.
func blockReason(t *testing.T, out string) string {
	t.Helper()
	var line struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if strings.Count(out, "\n") != 1 || json.Unmarshal([]byte(out), &line) != nil || line.Decision != "block" || line.Reason == "" {
		t.Fatalf("not one block line: %q", out)
	}
	return line.Reason
}

func reviewRecords(recs []trace.Record, stage string) []trace.Record {
	var out []trace.Record
	for _, r := range recs {
		if r.Stage == stage {
			out = append(out, r)
		}
	}
	return out
}

// flagRun gives the session's run the flagged changes given.
func flagRun(t *testing.T, scope constraints.Scope, flags ...constraints.FlaggedChange) {
	t.Helper()
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		for _, f := range flags {
			if f.Reason == "" {
				f.Reason = constraints.SignalReason(constraints.DriftSignal{Kind: f.Kind, Path: f.Path}, nil)
			}
			s.Run.Flagged = append(s.Run.Flagged, f)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A run with nothing flagged ends as it always did: nothing on stdout,
// nothing recorded.
func TestCleanRunStopWritesNothing(t *testing.T) {
	_, scope := driftSession(t, "review-clean", devconfig.LocalActionBlock)
	read := timelineTrace(t)
	if wrote, out := stopHook(t, scope, "Stop", false, "", false); wrote || out != "" {
		t.Fatalf("a clean run wrote %q", out)
	}
	for _, stage := range []string{"lms.review.sent", "lms.review.done", "lms.review.skipped"} {
		if n := len(reviewRecords(read(), stage)); n != 0 {
			t.Fatalf("%d %s records for a clean run", n, stage)
		}
	}
	if s, _ := constraints.Load(scope); s.Run.ReviewSent {
		t.Fatal("a clean run was marked reviewed")
	}
}

// A flagged run is held once: the agent gets the summary, the review is
// recorded, and the Stop that ends it records what changed without
// holding the run again.
func TestFlaggedRunIsReviewedOnce(t *testing.T) {
	_, scope := driftSession(t, "review-once", devconfig.LocalActionBlock)
	read := timelineTrace(t)
	flagRun(t, scope,
		constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea},
		constraints.FlaggedChange{Kind: constraints.SignalUnavailable})

	wrote, out := stopHook(t, scope, "Stop", false, "", false)
	if !wrote {
		t.Fatal("a flagged run was not reviewed")
	}
	reason := blockReason(t, out)
	for _, want := range []string{`"update the login page"`, "- src/api/a.ts: is outside the area the goal covers (outside_area).", ReviewInstruction} {
		if !strings.Contains(reason, want) {
			t.Fatalf("summary lacks %q:\n%s", want, reason)
		}
	}
	s, _ := constraints.Load(scope)
	if !s.Run.ReviewSent || !slices.Equal(s.Run.ReviewFiles, []string{"src/api/a.ts"}) {
		t.Fatalf("run = %+v", s.Run)
	}
	sent := reviewRecords(read(), "lms.review.sent")
	if len(sent) != 1 || sent[0].Outcome != "sent" || !strings.Contains(sent[0].Summary, "src/api/a.ts") {
		t.Fatalf("sent records = %+v", sent)
	}

	// The agent changes the file back, then stops again.
	if _, err := constraints.Update(scope, func(st *constraints.State) error {
		st.Run.ReviewChanged = []string{"src/api/a.ts"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for i, active := range []bool{true, false} {
		if wrote, out := stopHook(t, scope, "Stop", active, "I undid src/api/a.ts.", false); wrote || out != "" {
			t.Fatalf("stop %d after the review wrote %q", i+2, out)
		}
	}
	done := reviewRecords(read(), "lms.review.done")
	if len(done) != 1 || done[0].Outcome != "done" || !strings.Contains(done[0].Summary, "src/api/a.ts") {
		t.Fatalf("done records = %+v", done)
	}
	if _, ok := done[0].Detail["statement"]; ok {
		t.Fatalf("the agent's statement was kept with content capture off: %+v", done[0].Detail)
	}
	if s, _ := constraints.Load(scope); !s.Run.ReviewDone {
		t.Fatalf("run = %+v", s.Run)
	}
}

// With content capture on, the agent's closing statement is kept (redacted)
// with the review's end.
func TestReviewDoneKeepsTheStatementOnlyWithContentCapture(t *testing.T) {
	_, scope := driftSession(t, "review-statement", devconfig.LocalActionBlock)
	read := timelineTrace(t)
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	stopHook(t, scope, "Stop", false, "", true)
	key := "AKIA" + strings.Repeat("Q", 16)
	stopHook(t, scope, "Stop", true, "Kept src/api/a.ts; it serves the login call. "+key, true)
	done := reviewRecords(read(), "lms.review.done")
	if len(done) != 1 {
		t.Fatalf("done = %+v", done)
	}
	st, _ := done[0].Detail["statement"].(string)
	if !strings.Contains(st, "it serves the login call") || strings.Contains(st, key) {
		t.Fatalf("statement = %q", st)
	}
}

// stop_hook_active without a review of ours means another hook held the
// run: OpenBox does not hold it again, and says so in the trace.
func TestStopHookActiveWithoutAReviewDoesNotBlock(t *testing.T) {
	_, scope := driftSession(t, "review-active", devconfig.LocalActionBlock)
	read := timelineTrace(t)
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	if wrote, out := stopHook(t, scope, "Stop", true, "", false); wrote || out != "" {
		t.Fatalf("wrote %q", out)
	}
	if s, _ := constraints.Load(scope); s.Run.ReviewSent {
		t.Fatal("marked reviewed")
	}
	skipped := reviewRecords(read(), "lms.review.skipped")
	if len(skipped) != 1 || skipped[0].Summary != "reason=stop_hook_active" {
		t.Fatalf("skipped = %+v", skipped)
	}
}

// The agent stopped to ask the developer a drift question: holding the run
// would push it past the question, so the review waits.
func TestPendingDriftQuestionSkipsTheReview(t *testing.T) {
	_, scope := driftSession(t, "review-pending", devconfig.LocalActionBlock)
	read := timelineTrace(t)
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.Run.StartedAt = time.Now().UTC().Add(-time.Minute)
		s.Drift.PendingQuestion = &constraints.DriftPending{Question: "Is src/api/b.ts part of this task?", At: time.Now().UTC()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if wrote, out := stopHook(t, scope, "Stop", false, "", false); wrote || out != "" {
		t.Fatalf("wrote %q", out)
	}
	if s, _ := constraints.Load(scope); s.Run.ReviewSent {
		t.Fatal("marked reviewed")
	}
	skipped := reviewRecords(read(), "lms.review.skipped")
	if len(skipped) != 1 || skipped[0].Summary != "reason=pending_question" {
		t.Fatalf("skipped = %+v", skipped)
	}
}

// A drift question asked before this run began (left unanswered from an
// earlier prompt) does not hold back this run's review.
func TestDriftQuestionFromAnEarlierRunDoesNotSkipTheReview(t *testing.T) {
	_, scope := driftSession(t, "review-old-question", devconfig.LocalActionBlock)
	start := time.Now().UTC().Round(0)
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.Drift.PendingQuestion = &constraints.DriftPending{Question: "Is src/api/b.ts part of this task?", At: start.Add(-time.Minute)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	startRun(t, scope, start)
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	if wrote, out := stopHook(t, scope, "Stop", false, "", false); !wrote || !strings.Contains(blockReason(t, out), "src/api/a.ts") {
		t.Fatalf("an earlier run's question held back the review: %q", out)
	}
}

// On Codex an ask is a deny the agent relays, so it stops while the
// developer's question is open: an unanswered ask opened in this run skips
// the review. Claude Code asks natively and is not held back by one.
func TestOpenAskInThisRunSkipsTheReviewOnCodexOnly(t *testing.T) {
	for _, tc := range []struct {
		name                string
		noNativeAsk         bool
		askedBefore, answer bool
		skip                bool
	}{
		{name: "codex, open ask in this run", noNativeAsk: true, skip: true},
		{name: "codex, answered ask", noNativeAsk: true, answer: true},
		{name: "codex, open ask from an earlier run", noNativeAsk: true, askedBefore: true},
		{name: "claude code, open ask in this run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, scope := driftSession(t, "review-ask", devconfig.LocalActionBlock)
			read := timelineTrace(t)
			start := time.Now().UTC().Round(0)
			startRun(t, scope, start)
			flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
			at := start.Add(time.Second)
			if tc.askedBefore {
				at = start.Add(-time.Minute)
			}
			if _, err := constraints.Update(scope, func(s *constraints.State) error {
				rec := constraints.OpenAsk(s, constraints.AskRecord{RuleUID: "r-valid", Label: "validation", Method: constraints.MethodJudged, Reason: "q"}, at)
				if tc.answer {
					_, err := constraints.AnswerAsk(s, rec.ID, constraints.AskStop, at)
					return err
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			wrote, out := stopEvent(t, StopEvent{Scope: scope, Hook: "Stop", NoNativeAsk: tc.noNativeAsk})
			if wrote == tc.skip {
				t.Fatalf("wrote %t (%q), want skip %t", wrote, out, tc.skip)
			}
			skipped := reviewRecords(read(), "lms.review.skipped")
			if tc.skip && (len(skipped) != 1 || skipped[0].Summary != "reason=pending_ask") {
				t.Fatalf("skipped = %+v", skipped)
			}
			if s, _ := constraints.Load(scope); s.Run.ReviewSent == tc.skip {
				t.Fatalf("review sent %t", s.Run.ReviewSent)
			}
		})
	}
}

func TestSubagentStopNeverBlocks(t *testing.T) {
	_, scope := driftSession(t, "review-subagent", devconfig.LocalActionBlock)
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	if wrote, out := stopHook(t, scope, "SubagentStop", false, "", false); wrote || out != "" {
		t.Fatalf("SubagentStop wrote %q", out)
	}
	if s, _ := constraints.Load(scope); s.Run.ReviewSent {
		t.Fatal("a subagent's stop started the review")
	}
}

func TestLocalConstraintsOffNeverBlocks(t *testing.T) {
	_, scope := driftSession(t, "review-off", devconfig.LocalActionBlock)
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	devconfigtest.SetLocalConstraints(t, false)
	if wrote, out := stopHook(t, scope, "Stop", false, "", false); wrote || out != "" {
		t.Fatalf("wrote %q with local constraints off", out)
	}
}

// Two Stop hooks on the same state at once: the decision and the mark are
// one update under the session lock, so exactly one holds the run.
func TestConcurrentStopsBlockExactlyOnce(t *testing.T) {
	_, scope := driftSession(t, "review-race", devconfig.LocalActionBlock)
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	var wg sync.WaitGroup
	var mu sync.Mutex
	blocks := 0
	for range 4 {
		wg.Go(func() {
			if wrote, _ := stopHook(t, scope, "Stop", false, "", false); wrote {
				mu.Lock()
				blocks++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if blocks != 1 {
		t.Fatalf("%d blocks, want 1", blocks)
	}
}

// The agent undoing a flagged change outside the goal's area is not drift:
// no reminder, no question. Another file there still asks, and a broken
// constraint is still denied during the review.
func TestRevertingAFlaggedFileDuringTheReviewDoesNotRemindOrAsk(t *testing.T) {
	root, scope := goalJudgeSession(t, "review-revert")
	a := goalJudgeAgent{contract: denyContract{}}
	if stopped, _, _ := goalJudgeCall(t, a, scope, root, "src/api/a.ts", "change", "rv-1"); stopped {
		t.Fatal("first action was stopped before the model response")
	}
	if stopped, _, note := goalJudgeCall(t, a, scope, root, "src/login/page.ts", "change", "rv-2"); stopped || !strings.Contains(note, "src/api/a.ts") {
		t.Fatalf("model finding was not presented: %q", note)
	}
	if wrote, _ := stopHook(t, scope, "Stop", false, "", false); !wrote {
		t.Fatal("no review")
	}
	before, _ := constraints.Load(scope)
	r, out := driftWrite(t, scope, root, "src/api/a.ts", "rv-3")
	if r.Handled || r.Notification != "" || out != "" {
		t.Fatalf("reverting the flagged file: %+v %q", r, out)
	}
	after, _ := constraints.Load(scope)
	if after.Drift.PendingQuestion != nil || len(after.Run.Flagged) != len(before.Run.Flagged) || len(after.Drift.Reminded) != len(before.Drift.Reminded) {
		t.Fatalf("the revert counted as drift: %+v %+v", after.Drift, after.Run)
	}
}

func TestConstraintBreakDuringTheReviewIsStillDenied(t *testing.T) {
	goalEnv(t, true)
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock}}); err != nil {
		t.Fatal(err)
	}
	root, _ := seedLocalChecks(t, "review-deny")
	scope := testScope(t, "review-deny", root)
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.Run = constraints.Run{ReviewSent: true, ReviewFiles: []string{"example-backend/src/x.ts"},
			Flagged: []constraints.FlaggedChange{{Path: "example-backend/src/x.ts", Kind: constraints.SignalOutsideArea}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if r, out := driftWrite(t, scope, root, "example-backend/src/x.ts", "rv-deny"); !r.Handled || !strings.Contains(out, "C-2") {
		t.Fatalf("a constraint break during the review was let through: %s", out)
	}
}

// The summary, word for word: the goal and constraints as re-told, one line
// per flagged file and kind, then what to do.
func TestReviewSummaryGolden(t *testing.T) {
	s := constraints.State{}
	constraints.SetGoal(&s, "update the login page")
	constraints.AddConstraint(&s, "do not change example-backend", constraints.SourceCLI)
	s.Run.Flagged = []constraints.FlaggedChange{
		{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea, Reason: constraints.SignalReason(constraints.DriftSignal{Kind: constraints.SignalOutsideArea}, nil)},
		{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea, Reason: constraints.SignalReason(constraints.DriftSignal{Kind: constraints.SignalOutsideArea}, nil)},
		{Path: "package.json", Kind: constraints.SignalDependencyManifest, Reason: constraints.SignalReason(constraints.DriftSignal{Kind: constraints.SignalDependencyManifest}, nil)},
		{Kind: constraints.SignalUnavailable, Reason: constraints.SignalReason(constraints.DriftSignal{Kind: constraints.SignalUnavailable}, nil)},
		{Path: "src/login/form.tsx", Kind: constraints.FlagJudgedAllowed, Reason: "may break C-1; the developer let it through"},
	}
	want := constraints.Render(s) + "\n" +
		"OpenBox: before you hand back, review the changes OpenBox flagged in this run:\n" +
		"- src/api/a.ts: is outside the area the goal covers (outside_area).\n" +
		"- package.json: changes a dependency manifest (dependency_manifest).\n" +
		"- A change OpenBox could not read: could not be checked against the goal (unavailable).\n" +
		"- src/login/form.tsx: may break C-1; the developer let it through (judged_allowed).\n" +
		"Re-check each change above against the goal and constraints. Only undo edits you can independently confirm you made and that do not fit. Edit those files back yourself; " +
		"do not run git checkout, git restore, git reset or git stash on them, because that would also discard the developer's own uncommitted work. " +
		"Then say in one or two sentences what you kept and why."
	if got := reviewSummary(s); got != want {
		t.Fatalf("summary:\n%s\nwant:\n%s", got, want)
	}
}

// Many flags: one line per file and kind, at most maxReviewLines, then a
// count; the whole summary stays within its budget and keeps the
// instruction.
func TestReviewSummaryDedupesAndCaps(t *testing.T) {
	s := constraints.State{}
	constraints.SetGoal(&s, strings.Repeat("goal words ", 2000))
	for i := range 30 {
		for range 2 {
			s.Run.Flagged = append(s.Run.Flagged, constraints.FlaggedChange{Path: fmt.Sprintf("src/%s/f%02d.ts", strings.Repeat("d", 400), i),
				Kind: constraints.SignalOutsideArea, Reason: constraints.SignalReason(constraints.DriftSignal{Kind: constraints.SignalOutsideArea}, nil)})
		}
	}
	got := reviewSummary(s)
	if n := strings.Count(got, "\n- "); n != maxReviewLines {
		t.Fatalf("%d lines, want %d", n, maxReviewLines)
	}
	if !strings.Contains(got, "\nAnd 10 more flagged changes.\n") || !strings.HasSuffix(got, ReviewInstruction) || len(got) > reviewMaxBytes {
		t.Fatalf("summary (%d bytes) lacks the count or the instruction:\n%s", len(got), got[max(0, len(got)-600):])
	}
}

// Notify mode tells the agent and never asks, but the change is still
// flagged, so the run ends with the review.
func TestNotifyModeFlagsForTheReview(t *testing.T) {
	root, scope := driftSession(t, "review-notify", devconfig.LocalActionNotify)
	scriptJudge(t, map[string]string{constraints.GoalItemID: constraints.TextBreaks})
	a := goalJudgeAgent{contract: denyContract{}}
	for _, path := range []string{"src/api/a.ts", "src/login/page.ts"} {
		if stopped, out, _ := goalJudgeCall(t, a, scope, root, path, "change", path); stopped {
			t.Fatalf("notify mode denied: %q", out)
		}
	}
	if wrote, out := stopHook(t, scope, "Stop", false, "", false); !wrote || !strings.Contains(blockReason(t, out), "src/api/a.ts") {
		t.Fatalf("no review in notify mode: %q", out)
	}
}

// A judged check's break the developer let through is flagged when the
// retry runs.
func TestJudgedBreakTheDeveloperAllowedIsFlagged(t *testing.T) {
	root, scope := driftSession(t, "review-judged", devconfig.LocalActionBlock)
	s, _ := constraints.Load(scope)
	x := testDecision(t, s, root, "src/login/Button.tsx", "jv-1")
	x.judged = true
	x.reservation = toolReservationFor(context.Background(), scope, x.attempt, x.toolUseID)
	x.elig = constraints.Eligibility{Verdict: constraints.VerdictEnforce}
	x.jf = constraints.Finding{ConstraintUID: constraints.ReuseUID, DisplayID: constraints.ReuseDisplayID, Kind: constraints.KindJudged,
		Result: constraints.ResultUnavailable, Reason: "timeout", Path: root + "/src/login/Button.tsx"}
	// The developer answers `ack reuse exception` to the check that could
	// not run: an override of this exact call.
	s.Judged = &constraints.JudgedState{Pending: &constraints.PendingFinding{ConstraintUID: constraints.ReuseUID,
		Result: constraints.ResultUnavailable, Attempt: x.attempt.Fingerprint}}
	// The exception is lasting: the developer confirmed it out of band.
	approvalsigtest.Confirmed(t, false)
	if line, err := constraints.ApplyReuseAck(&s, constraints.ReuseAckException, "the check timed out"); err != nil || !strings.Contains(line, "acknowledged") {
		t.Fatalf("ack line = %q, %v", line, err)
	}
	st := s
	if err := x.decide(&st); err != nil {
		t.Fatal(err)
	}
	// The developer's answer stays for that exact call.
	if x.deny || len(st.Overrides) != 1 {
		t.Fatalf("deny %t, overrides %+v", x.deny, st.Overrides)
	}
	if len(st.Run.Flagged) != 1 || st.Run.Flagged[0].Kind != constraints.FlagJudgedAllowed || st.Run.Flagged[0].Path != "src/login/Button.tsx" {
		t.Fatalf("flagged = %+v", st.Run.Flagged)
	}
}

// A change that ran is recorded as changed during the review.
func TestPostToolRecordsFilesChangedDuringTheReview(t *testing.T) {
	root, scope := driftSession(t, "review-post", devconfig.LocalActionBlock)
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.Run = constraints.Run{ReviewSent: true, ReviewFiles: []string{"src/api/a.ts"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	in, _ := json.Marshal(map[string]string{"file_path": root + "/src/api/a.ts", "content": "x"})
	PostToolLocal(io.Discard, log.New(io.Discard, "", 0), scope, "PostToolUse", root, "Write", in, "pt-1")
	if s, _ := constraints.Load(scope); !slices.Equal(s.Run.ReviewChanged, []string{"src/api/a.ts"}) {
		t.Fatalf("changed = %q", s.Run.ReviewChanged)
	}
}

// A change made while a session constraint is not checked yet (its check
// not compiled) is flagged once per file; an authored rule with no check
// is not, since it may stay unchecked for good.
func TestPerCallFlagsChangesWhileASessionConstraintIsNotCheckedYet(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, nil)
	unchecked := rule("r-hand", "hand-written", nil)
	unchecked.Check = json.RawMessage("null")
	if res, _ := f.run(t, "Write", f.edit(t, "src/app.ts", "x"), unchecked); res.Handled {
		t.Fatal("asked")
	}
	if s, _ := constraints.Load(f.scope); s.Run.Flagged != nil {
		t.Fatalf("an authored rule without a check flagged: %+v", s.Run.Flagged)
	}
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		constraints.AddConstraint(s, "Do not make any changes on example-backend", constraints.SourceCLI)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		f.run(t, "Write", f.edit(t, "src/app.ts", "x"), unchecked)
	}
	s, _ := constraints.Load(f.scope)
	if len(s.Run.Flagged) != 1 || s.Run.Flagged[0].Kind != constraints.FlagNotChecked || s.Run.Flagged[0].Path != "src/app.ts" ||
		!strings.Contains(s.Run.Flagged[0].Reason, "C-1") {
		t.Fatalf("flagged = %+v", s.Run.Flagged)
	}
}

// A judged break the developer answered continue to is flagged when the
// retry runs; the asked call itself, which did not run, is not.
func TestPerCallFlagsAJudgedBreakTheDeveloperContinued(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	f := newPerCall(t)
	scriptJudge(t, map[string]string{"r-valid": constraints.TextBreaks})
	f.did(t, "Write", f.edit(t, "src/api/users.ts", "app.post('/users', h)"), validationRule)
	edit := f.edit(t, "src/api/orders.ts", "app.post('/orders', h)")
	if res, _ := f.run(t, "Write", edit, validationRule); !res.Handled {
		t.Fatal("not asked")
	}
	if s, _ := constraints.Load(f.scope); s.Run.Flagged != nil {
		t.Fatalf("the asked call was flagged: %+v", s.Run.Flagged)
	}
	if _, err := AnswerQuestion(f.scope, "Q-1", AnswerContinue, time.Now()); err != nil {
		t.Fatal(err)
	}
	if res, _ := f.run(t, "Write", edit, validationRule); res.Handled {
		t.Fatal("the continued retry was asked again")
	}
	s, _ := constraints.Load(f.scope)
	if len(s.Run.Flagged) != 1 || s.Run.Flagged[0].Kind != constraints.FlagJudgedAllowed || s.Run.Flagged[0].Path != "src/api/orders.ts" ||
		!strings.Contains(s.Run.Flagged[0].Reason, "new-api-endpoints-need-validation") {
		t.Fatalf("flagged = %+v", s.Run.Flagged)
	}
}

// A session constraint whose check stays uncompiled (the on-device helper
// is down, so the compile is retried later) flags once per run, not once
// per change: the review names it once. A new run may flag it once again.
// A constraint whose compile definitively failed holds an advisory check
// and never flags.
func TestUncompiledConstraintFlagsOncePerRun(t *testing.T) {
	f := newPerCall(t)
	scriptJudge(t, nil)
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		constraints.AddConstraint(s, "Do not make any changes on example-backend", constraints.SourceCLI)
		constraints.AddConstraint(s, "Keep the API stable", constraints.SourceCLI)
		failed := constraints.AddConstraint(s, "Follow the house style", constraints.SourceCLI)
		failed.Check = &constraints.Check{Kind: constraints.KindAdvisory, Reason: "the local model could not classify it (unparseable)"}
		s.Accepted.Constraints[len(s.Accepted.Constraints)-1] = failed
		s.Run = constraints.Run{StartedAt: time.Now().UTC()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	notChecked := func() []constraints.FlaggedChange {
		s, _ := constraints.Load(f.scope)
		var out []constraints.FlaggedChange
		for _, fc := range s.Run.Flagged {
			if fc.Kind == constraints.FlagNotChecked {
				out = append(out, fc)
			}
		}
		return out
	}
	for _, rel := range []string{"src/a.ts", "src/b.ts", "src/c.ts", "src/a.ts"} {
		f.run(t, "Write", f.edit(t, rel, "x"))
	}
	got := notChecked()
	if len(got) != 2 || got[0].Path != "src/a.ts" || !strings.Contains(got[0].Reason, "C-1") || !strings.Contains(got[1].Reason, "C-2") {
		t.Fatalf("not-checked flags = %+v, want one each for C-1 and C-2", got)
	}
	for _, fc := range got {
		if strings.Contains(fc.Reason, "C-3") {
			t.Fatalf("a constraint that failed to compile flagged: %+v", fc)
		}
	}
	if s := reviewSummary(loadState(t, f.scope)); strings.Count(s, "(not_checked)") != 2 {
		t.Fatalf("the review does not name each unchecked constraint once:\n%s", s)
	}
	PromptRun(log.New(io.Discard, "", 0), GoalEvent{Scope: f.scope, Prompt: "next task"})
	f.run(t, "Write", f.edit(t, "src/d.ts", "x"))
	f.run(t, "Write", f.edit(t, "src/e.ts", "x"))
	if got := notChecked(); len(got) != 2 || got[0].Path != "src/d.ts" {
		t.Fatalf("the next run's not-checked flags = %+v", got)
	}
}

func loadState(t *testing.T, scope constraints.Scope) constraints.State {
	t.Helper()
	s, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A review that could not be written was never sent: nothing claims it on
// the timeline, the run is not marked reviewed (so drift on its files is not
// waved through), and the next Stop may send it.
func TestReviewThatIsNotWrittenIsNotRecorded(t *testing.T) {
	for _, tc := range []struct {
		name string
		out  io.Writer
		cap  int
	}{
		{"stdout refuses the line", failWriter{}, 0},
		{"the line cannot fit the output cap", &bytes.Buffer{}, 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, scope := driftSession(t, "review-unwritten", devconfig.LocalActionBlock)
			read := timelineTrace(t)
			flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
			if EndOfRunReview(context.Background(), log.New(io.Discard, "", 0), tc.out, StopEvent{Scope: scope, Hook: "Stop", MaxLineBytes: tc.cap}) {
				t.Fatal("reported a review it did not write")
			}
			if sent := reviewRecords(read(), "lms.review.sent"); len(sent) != 0 {
				t.Fatalf("an unwritten review was traced as sent: %+v", sent)
			}
			s, _ := constraints.Load(scope)
			if s.Run.ReviewSent || s.Run.ReviewFiles != nil || s.Run.ReviewReason != "" || len(s.Run.Flagged) != 1 {
				t.Fatalf("run = %+v", s.Run)
			}
		})
	}
}

// The run remembers the review it sent (as a hash), so the review text
// coming back as a prompt is recognised as the review going on.
func TestSentReviewIsRemembered(t *testing.T) {
	_, scope := driftSession(t, "review-remembered", devconfig.LocalActionBlock)
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	_, out := stopHook(t, scope, "Stop", false, "", false)
	reason := blockReason(t, out)
	if s, _ := constraints.Load(scope); s.Run.ReviewReason != constraints.TextHash(reason) || strings.Contains(fmt.Sprint(s.Run), reason) {
		t.Fatalf("run = %+v", s.Run)
	}
}

// An agent that turns the review into a prompt (Codex makes a Stop block's
// reason the next prompt's text) sends exactly the review text: it is not
// queued for extraction, does not start a new run and adds no constraint.
// The Stop after it ends the review. Any other prompt starts a new run and
// is queued.
func TestReviewTextAsAPromptIsNotANewPrompt(t *testing.T) {
	_, scope := driftSession(t, "review-continuation", devconfig.LocalActionBlock)
	spawned := captureSpawn(t)
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	_, out := stopHook(t, scope, "Stop", false, "", false)
	reason := blockReason(t, out)
	before, _ := constraints.Load(scope)

	var buf bytes.Buffer
	PromptGoalHooks(log.New(io.Discard, "", 0), "UserPromptSubmit", GoalEvent{Scope: scope, Prompt: reason}, &buf)
	after, _ := constraints.Load(scope)
	if len(*spawned) != 0 || after.PendingExtraction != nil || after.PromptRevision != before.PromptRevision {
		t.Fatalf("the review text was queued: spawned %v pending %+v", *spawned, after.PendingExtraction)
	}
	if !reflect.DeepEqual(after.Run, before.Run) {
		t.Fatalf("the review text started a new run: %+v", after.Run)
	}
	if wrote, out := stopHook(t, scope, "Stop", true, "", false); wrote || out != "" {
		t.Fatalf("the Stop after the review held again: %q", out)
	}
	if s, _ := constraints.Load(scope); !s.Run.ReviewDone {
		t.Fatalf("the review did not end: %+v", s.Run)
	}

	PromptGoalHooks(log.New(io.Discard, "", 0), "UserPromptSubmit", GoalEvent{Scope: scope, Prompt: "now fix the signup page"}, &buf)
	s, _ := constraints.Load(scope)
	if len(*spawned) != 1 || s.PendingExtraction == nil || s.Run.Flagged != nil || s.Run.ReviewSent {
		t.Fatalf("a new prompt: spawned %v pending %+v run %+v", *spawned, s.PendingExtraction, s.Run)
	}
}

// Every developer prompt that reaches the goal hooks starts a new run, also
// one whose text the goal memory may not read (a prompt the core gate
// answered, or one the safety check marked private): the last run's flags
// and review do not carry into it. A prompt with no text (a turn the tool
// injected) starts nothing.
func TestPromptRunStartsARunWithoutQueueing(t *testing.T) {
	_, scope := driftSession(t, "prompt-run", devconfig.LocalActionBlock)
	spawned := captureSpawn(t)
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	logger := log.New(io.Discard, "", 0)
	if PromptRun(logger, GoalEvent{Scope: scope}) {
		t.Fatal("an empty prompt continued a review")
	}
	if s, _ := constraints.Load(scope); len(s.Run.Flagged) != 1 {
		t.Fatalf("an injected turn started a run: %+v", s.Run)
	}
	start := time.Now().UTC().Add(-time.Second)
	if PromptRun(logger, GoalEvent{Scope: scope, Prompt: "my AWS key is AKIA... use it"}) {
		t.Fatal("a private prompt continued a review")
	}
	s, _ := constraints.Load(scope)
	if s.Run.Flagged != nil || s.Run.StartedAt.Before(start) || s.PendingExtraction != nil || len(*spawned) != 0 {
		t.Fatalf("run %+v pending %+v spawned %v", s.Run, s.PendingExtraction, *spawned)
	}
}

// A prompt the parent agent wrote for a subagent is not the developer's: it
// starts no run, is not queued, and does not take a re-tell owed to the
// developer's next prompt.
func TestSubagentPromptLeavesTheGoalMemoryAlone(t *testing.T) {
	_, scope := driftSession(t, "subagent-prompt", devconfig.LocalActionBlock)
	spawned := captureSpawn(t)
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	RetellOnNextPrompt(log.New(io.Discard, "", 0), scope)
	before, _ := constraints.Load(scope)
	ev := GoalEvent{Scope: scope, Prompt: "search the billing service; do not touch the tests", Subagent: true}
	if PromptRun(log.New(io.Discard, "", 0), ev) {
		t.Fatal("a subagent prompt continued the review")
	}
	var out bytes.Buffer
	if PromptGoalHooks(log.New(io.Discard, "", 0), "UserPromptSubmit", ev, &out) || out.Len() != 0 {
		t.Fatalf("a subagent prompt was answered: %q", out.String())
	}
	after, _ := constraints.Load(scope)
	if len(*spawned) != 0 || after.PendingExtraction != nil || !reflect.DeepEqual(after.Run, before.Run) || !after.InjectionPending {
		t.Fatalf("spawned %v pending %+v run %+v injection pending %t", *spawned, after.PendingExtraction, after.Run, after.InjectionPending)
	}
}

// A prompt from a session no person may be attending (an agent's nested
// CLI) does not take the goal block a compaction left owed, nor a
// workflow-rule re-tell: they wait for the developer's next prompt. Nor
// does it start a run when the goal memory does not read it (the core gate
// answered it, or it is private). The developer's own prompt does both.
func TestUnattendedPromptLeavesTheOwedReinjectionAndTheRun(t *testing.T) {
	_, scope := driftSession(t, "unattended-prompt", devconfig.LocalActionBlock)
	captureSpawn(t)
	logger := log.New(io.Discard, "", 0)
	RetellOnNextPrompt(logger, scope)
	before, _ := constraints.Load(scope)
	if !before.InjectionPending {
		t.Fatal("the fixture owes no re-injection")
	}
	nested := SetSessionProbeForTest(map[string]string{claudeAttended: "0"}, "sh", "claude", "zsh", "claude")
	var out bytes.Buffer
	wrote, consumed := HandleDeveloperPrompt(t.Context(), logger, &out, DeveloperPrompt{Hook: "UserPromptSubmit",
		Event: GoalEvent{Scope: scope, Prompt: "continue with the migration", PromptID: "nested"}, Typed: true, Trusted: true})
	UnreadPromptRun(logger, GoalEvent{Scope: scope, Prompt: "a prompt the core gate answered"})
	nested()
	after, _ := constraints.Load(scope)
	if wrote || consumed || out.Len() != 0 || !after.InjectionPending || after.InjectedRevision != before.InjectedRevision ||
		after.RetoldRuleFingerprint != before.RetoldRuleFingerprint || !reflect.DeepEqual(after.Run, before.Run) {
		t.Fatalf("the unattended prompt took the session's re-injection or run: wrote %v consumed %v out %q pending %v run %+v",
			wrote, consumed, out.String(), after.InjectionPending, after.Run)
	}

	defer SetSessionProbeForTest(map[string]string{claudeAttended: "1"})()
	UnreadPromptRun(logger, GoalEvent{Scope: scope, Prompt: "a prompt the core gate answered"})
	if s, _ := constraints.Load(scope); !s.Run.StartedAt.After(before.Run.StartedAt) {
		t.Fatalf("the developer's unread prompt started no run: %+v", s.Run)
	}
	out.Reset()
	if wrote, _ := HandleDeveloperPrompt(t.Context(), logger, &out, DeveloperPrompt{Hook: "UserPromptSubmit",
		Event: GoalEvent{Scope: scope, Prompt: "continue with the migration", PromptID: "typed"}, Typed: true, Trusted: true}); !wrote {
		t.Fatalf("the developer's prompt did not receive the owed block: %q", out.String())
	}
	if s, _ := constraints.Load(scope); s.InjectionPending {
		t.Fatal("the owed block was not marked delivered")
	}
}

func TestTimelineReviewWriteErrorsPreserveBytes(t *testing.T) {
	for _, mode := range []string{"zero", "partial", "full"} {
		t.Run(mode, func(t *testing.T) {
			_, scope := driftSession(t, "review-write", devconfig.LocalActionBlock)
			read := timelineTrace(t)
			flagRun(t, scope, constraints.FlaggedChange{Path: "file.go", Kind: "intent_drift", Reason: "reason"})
			wrote := EndOfRunReview(context.Background(), log.New(io.Discard, "", 0), timelineErrorWriter(mode), StopEvent{Scope: scope, Hook: "Stop"})
			if wrote != (mode != "zero") {
				t.Fatal("review output ownership changed")
			}
			rows := reviewRecords(read(), "activity.review")
			if len(rows) != 1 {
				t.Fatalf("evidence count=%d", len(rows))
			}
			g := rows[0].Activity.Governance
			state := "failed"
			if mode == "partial" {
				state = "partial"
			}
			if g.Emitted != (mode != "zero") || g.WriteState != state || rows[0].Activity.Execution == "prevented" {
				t.Fatalf("incorrect review write evidence: %+v", g)
			}
		})
	}
}
