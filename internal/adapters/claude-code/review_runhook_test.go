package claudecode

import (
	"log"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

func claudeStopPayload(sid, cwd string, active bool, agentID string) string {
	name, agent := "Stop", ""
	if agentID != "" {
		name, agent = "SubagentStop", `,"agent_id":"`+agentID+`","agent_type":"Explore"`
	}
	a := "false"
	if active {
		a = "true"
	}
	return `{"hook_event_name":"` + name + `","session_id":"` + sid + `","cwd":"` + cwd + `","stop_hook_active":` + a + agent +
		`,"last_assistant_message":"done"}`
}

// stopReason reads a Stop block line.
func stopReason(t *testing.T, out string) string {
	t.Helper()
	lines := hookLines(t, out)
	if len(lines) != 1 || lines[0]["decision"] != "block" {
		t.Fatalf("Stop output = %q, want one block line", out)
	}
	r, _ := lines[0]["reason"].(string)
	return r
}

// remindAuthEdit delivers a modeled goal finding and flags the change.
// agentID makes the receiving hook a subagent's call.
func remindAuthEdit(t *testing.T, sid, fe, toolUseID, agentID string) {
	t.Helper()
	payload := preToolPayload(sid, fe, "Edit", toolUseID, map[string]string{"file_path": filepath.Join(fe, "src/api/auth.ts"),
		"old_string": "'/login'", "new_string": "'/v2/login'"})
	if agentID != "" {
		payload = strings.TrimSuffix(payload, "}") + `,"agent_id":"` + agentID + `","agent_type":"Explore"}`
	}
	seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/auth.ts")
	if out := hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, payload, sid, agentID); !strings.Contains(out, modeledGoalReason) {
		t.Fatalf("the edit did not remind: %q", out)
	}
}

// Without a flagged change, Stop writes nothing and still emits the turn
// (TestRunHook_StopEmitsOneDisjointPairPerFiring); with one, the first Stop
// holds the run with the review and the next does not.
func TestStopReviewsAFlaggedRunOnce_Claude(t *testing.T) {
	alignEnv(t)
	const sid = "sess-review"
	fe := driftRepo(t, sid)
	if out := runHookOut(t, "Stop", claudeStopPayload(sid, fe, false, "")); out != "" {
		t.Fatalf("a clean run's Stop wrote %q", out)
	}
	remindAuthEdit(t, sid, fe, "toolu_r0", "")
	reason := stopReason(t, runHookOut(t, "Stop", claudeStopPayload(sid, fe, false, "")))
	for _, want := range []string{"rework the OpenBox login page", "- src/api/auth.ts: may not serve the session goal", hookflow.ReviewInstruction} {
		if !strings.Contains(reason, want) {
			t.Fatalf("review lacks %q:\n%s", want, reason)
		}
	}
	if out := runHookOut(t, "Stop", claudeStopPayload(sid, fe, true, "")); out != "" {
		t.Fatalf("the Stop after the review wrote %q", out)
	}
}

// A subagent's edit flags into the parent's run (subagent hooks carry the
// parent's session id); SubagentStop never holds the subagent, and the
// parent's Stop lists the file.
func TestSubagentFlagsAreReviewedAtTheParentsStop_Claude(t *testing.T) {
	alignEnv(t)
	const sid = "sess-review-sub"
	fe := driftRepo(t, sid)
	remindAuthEdit(t, sid, fe, "toolu_s0", "agent-1")
	if out := runHookOut(t, "SubagentStop", claudeStopPayload(sid, fe, false, "agent-1")); out != "" {
		t.Fatalf("SubagentStop wrote %q", out)
	}
	if reason := stopReason(t, runHookOut(t, "Stop", claudeStopPayload(sid, fe, false, ""))); !strings.Contains(reason, "src/api/auth.ts") {
		t.Fatalf("the parent's review lacks the subagent's file:\n%s", reason)
	}
}

// The agent stops on a drift question: no review while it waits. The
// developer's `ack drift` prompt is consumed as an answer, not a new task,
// so the run and its flags carry over and the review follows at the next
// Stop.
func TestDriftQuestionDefersTheReviewAndAnAckKeepsTheRun_Claude(t *testing.T) {
	// The developer confirmed each lasting answer (the confirmation
	// process itself is covered by cmd/openbox and hookflow tests).
	approvalsigtest.Confirmed(t, false)
	alignEnv(t)
	const sid = "sess-review-ack"
	fe := driftRepo(t, sid)
	remindAuthEdit(t, sid, fe, "toolu_a0", "")
	client := filepath.Join(fe, "src/api/client.ts")
	ask := preToolPayload(sid, fe, "Write", "toolu_a1", map[string]string{"file_path": client, "content": "export const c = 1\n"})
	seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/auth.ts")
	if decision, _ := denyOf(t, hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, ask, sid, "")); decision != ccDecisionDeny {
		t.Fatal("the repeat did not ask")
	}
	if out := runHookOut(t, "Stop", claudeStopPayload(sid, fe, false, "")); out != "" {
		t.Fatalf("the review ran while a drift question was open: %q", out)
	}
	ack := strings.TrimSuffix(promptPayload(sid, "ack drift exception the client needs it"), "}") + `,"prompt_id":"developer-ack"}`
	runHookOut(t, "UserPromptSubmit", ack)
	if s, _ := constraints.Load(goalScopeOf(t, sid)); len(s.Run.Flagged) == 0 || s.Drift.PendingQuestion != nil {
		t.Fatalf("after the ack: run %+v pending %+v", s.Run, s.Drift.PendingQuestion)
	}
	if reason := stopReason(t, runHookOut(t, "Stop", claudeStopPayload(sid, fe, false, ""))); !strings.Contains(reason, "src/api/auth.ts") {
		t.Fatalf("review = %s", reason)
	}
}

// stampWriter records when each write reached stdout.
type stampWriter struct {
	mu  sync.Mutex
	at  []time.Time
	buf strings.Builder
}

func (w *stampWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.at = append(w.at, time.Now())
	return w.buf.Write(p)
}

// The review is decided and written before the turn's usage is read, so a
// slow transcript cannot keep the block from reaching the agent.
func TestReviewIsWrittenBeforeTheTurnIsEmitted_Claude(t *testing.T) {
	alignEnv(t)
	t.Setenv(devconfig.EnvFinops, "1")
	const sid = "sess-review-slow"
	fe := driftRepo(t, sid)
	remindAuthEdit(t, sid, fe, "toolu_t0", "")
	var started time.Time
	prev := turnEmitter
	t.Cleanup(func() { turnEmitter = prev })
	turnEmitter = func(*Adapter, *log.Logger, HookName, *HookEvent, ...hookflow.TraceActivity) {
		started = time.Now()
		time.Sleep(200 * time.Millisecond)
	}
	var w stampWriter
	RunHook("Stop", strings.NewReader(claudeStopPayload(sid, fe, false, "")), &w, nopLogger())
	if started.IsZero() {
		t.Fatal("the turn was not emitted")
	}
	stopReason(t, w.buf.String())
	if len(w.at) == 0 || !w.at[0].Before(started) {
		t.Fatalf("the review was written at %v, the turn emission started at %v", w.at, started)
	}
}

// In bypassPermissions an ask is a deny the agent relays, so the agent stops
// while the developer's question is open: the review waits, as on Codex.
// In a mode with Claude Code's own prompt it does not.
func TestOpenAskSkipsTheReviewWhereAsksAreDenies_Claude(t *testing.T) {
	for _, tc := range []struct {
		mode   string
		review bool
	}{
		{"bypassPermissions", false},
		{"default", true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			alignEnv(t)
			sid := "sess-review-ask-" + tc.mode
			fe := driftRepo(t, sid)
			remindAuthEdit(t, sid, fe, "toolu_q0", "")
			if _, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error {
				constraints.OpenAsk(s, constraints.AskRecord{RuleUID: "r-valid", Label: "validation", Method: constraints.MethodJudged, Reason: "q"}, time.Now().UTC())
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			stop := strings.TrimSuffix(claudeStopPayload(sid, fe, false, ""), "}") + `,"permission_mode":"` + tc.mode + `"}`
			out := runHookOut(t, "Stop", stop)
			if got := out != ""; got != tc.review {
				t.Fatalf("review written = %t, want %t: %q", got, tc.review, out)
			}
		})
	}
}

// A historical model finding must not become a reminder on a call Core
// denied, or prevent the next attempt from proceeding. The goal check cannot
// decide here, so it only warns, and each attempt goes straight to Core.
// Content capture is off, which withholds nothing from the local check.
func TestReminderOnACallCoreDeniesIsNotKept_Claude(t *testing.T) {
	alignEnv(t)
	lmstest.GoalScorer(t, func(string) string { return "insufficient" })
	t.Setenv(devconfig.EnvContentCapture, "0")
	const sid = "sess-remind-core-deny"
	fe := driftRepo(t, sid)
	f := fakecore.New(t, fakecore.Script{Default: `{"verdict":"allow"}`,
		Verdicts: map[string]string{"toolu_cd0": `{"verdict":"block","reason":"not now","policy_id":"cc-pol"}`}})
	evalCreds(t, f.URL())
	edit := func(id string) string {
		return preToolPayload(sid, fe, "Edit", id, map[string]string{"file_path": filepath.Join(fe, "src/api/auth.ts"),
			"old_string": "'/login'", "new_string": "'/v2/login'"})
	}
	seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/auth.ts")
	first := runHookOut(t, "PreToolUse", edit("toolu_cd0"))
	if decision, reason := denyOf(t, first); decision != ccDecisionDeny || !strings.Contains(reason, "not now") {
		t.Fatalf("independent Core denial missing: %q", first)
	}
	if s, _ := constraints.Load(goalScopeOf(t, sid)); s.Drift.Reminded != nil || s.Run.Flagged != nil {
		t.Fatalf("a denied call kept its reminder: reminded %+v flagged %+v", s.Drift.Reminded, s.Run.Flagged)
	}
	out := runHookOut(t, "PreToolUse", edit("toolu_cd1"))
	if !undecidedGoalQuiet(out) || strings.Contains(out, "permissionDecision") {
		t.Fatalf("the retry was not allowed: %q", out)
	}
	s, _ := constraints.Load(goalScopeOf(t, sid))
	if len(s.Run.Flagged) != 0 || len(s.Drift.Reminded) != 0 {
		t.Fatal("fresh pre-action verdict created a legacy reminder")
	}
}

// A prompt the core gate answers is still the developer's next prompt: it
// starts a new run, so the last run's flags are not reviewed again.
func TestPromptTheCoreGateAnswersStartsANewRun_Claude(t *testing.T) {
	alignEnv(t)
	const sid = "sess-run-core-prompt"
	fe := driftRepo(t, sid)
	remindAuthEdit(t, sid, fe, "toolu_p0", "")
	serveVerdict(t, `{"verdict":"block","reason":"prompt refused","policy_id":"cc-pol"}`)
	before := time.Now().UTC().Add(-time.Second)
	if out := runHookOut(t, "UserPromptSubmit", promptPayload(sid, "now refactor the billing module")); !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("core did not answer the prompt: %q", out)
	}
	if s, _ := constraints.Load(goalScopeOf(t, sid)); s.Run.Flagged != nil || s.Run.StartedAt.Before(before) || s.PendingExtraction != nil {
		t.Fatalf("run %+v pending %+v", s.Run, s.PendingExtraction)
	}
}

// A prompt whose payload names a subagent was written by the parent agent:
// it is not extracted from, starts no run and leaves a re-tell owed to the
// developer's next prompt.
func TestSubagentPromptIsNotTheDevelopers_Claude(t *testing.T) {
	alignEnv(t)
	const sid = "sess-subagent-prompt"
	fe := driftRepo(t, sid)
	remindAuthEdit(t, sid, fe, "toolu_sp0", "")
	if _, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error { s.InjectionPending = true; return nil }); err != nil {
		t.Fatal(err)
	}
	before, _ := constraints.Load(goalScopeOf(t, sid))
	payload := strings.TrimSuffix(promptPayload(sid, "search the billing service; do not touch the tests"), "}") + `,"agent_id":"agent-1","agent_type":"Explore"}`
	if out := runHookOut(t, "UserPromptSubmit", payload); strings.Contains(out, "OpenBox session goal") {
		t.Fatalf("the subagent took the developer's re-tell: %q", out)
	}
	after, _ := constraints.Load(goalScopeOf(t, sid))
	if after.PendingExtraction != nil || after.PromptRevision != before.PromptRevision || len(after.Run.Flagged) != 1 || !after.InjectionPending {
		t.Fatalf("pending %+v run %+v injection pending %t", after.PendingExtraction, after.Run, after.InjectionPending)
	}
}
