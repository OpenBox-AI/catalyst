package codex

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func codexStop(sid, cwd string, active bool, agentID string) string {
	m := map[string]any{"hook_event_name": "Stop", "session_id": sid, "cwd": cwd, "turn_id": "t1",
		"stop_hook_active": active, "last_assistant_message": "done"}
	if agentID != "" {
		m["hook_event_name"], m["agent_id"], m["agent_type"] = "SubagentStop", agentID, "worker"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// codexStopReason reads a Stop block line.
func codexStopReason(t *testing.T, out string) string {
	t.Helper()
	var line struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if strings.Count(out, "\n") != 1 || json.Unmarshal([]byte(out), &line) != nil || line.Decision != "block" {
		t.Fatalf("Stop output = %q, want one block line", out)
	}
	return line.Reason
}

// codexRemindAuth delivers the Model Judge finding about src/api/auth.ts: the
// agent is reminded and the change flagged. agentID makes it a subagent's.
func codexRemindAuth(t *testing.T, sid, fe, callID, agentID string) {
	t.Helper()
	payload := codexPreTool(sid, fe, "apply_patch", callID, patchAuth())
	if agentID != "" {
		payload = strings.TrimSuffix(payload, "}") + `,"agent_id":"` + agentID + `","agent_type":"worker"}`
	}
	seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/auth.ts")
	if out := hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, payload, sid, agentID); !strings.Contains(out, modeledGoalReason) {
		t.Fatalf("the patch did not remind: %q", out)
	}
}

func TestStopReviewsAFlaggedRunOnce_Codex(t *testing.T) {
	alignEnv(t)
	const sid = "thr-review"
	fe := driftRepoAt(t, t.TempDir(), sid)
	if out, _ := runHook(t, "Stop", codexStop(sid, fe, false, "")); out != "" {
		t.Fatalf("a clean run's Stop wrote %q", out)
	}
	codexRemindAuth(t, sid, fe, "call-r0", "")
	out, _ := runHook(t, "Stop", codexStop(sid, fe, false, ""))
	reason := codexStopReason(t, out)
	for _, want := range []string{"rework the OpenBox login page", "- src/api/auth.ts: may not serve the session goal", hookflow.ReviewInstruction} {
		if !strings.Contains(reason, want) {
			t.Fatalf("review lacks %q:\n%s", want, reason)
		}
	}
	if out, _ := runHook(t, "Stop", codexStop(sid, fe, true, "")); out != "" {
		t.Fatalf("the Stop after the review wrote %q", out)
	}
}

func TestSubagentFlagsAreReviewedAtTheParentsStop_Codex(t *testing.T) {
	alignEnv(t)
	const sid = "thr-review-sub"
	fe := driftRepoAt(t, t.TempDir(), sid)
	codexRemindAuth(t, sid, fe, "call-s0", "agent-1")
	if out, _ := runHook(t, "SubagentStop", codexStop(sid, fe, false, "agent-1")); out != "" {
		t.Fatalf("SubagentStop wrote %q", out)
	}
	out, _ := runHook(t, "Stop", codexStop(sid, fe, false, ""))
	if reason := codexStopReason(t, out); !strings.Contains(reason, "src/api/auth.ts") {
		t.Fatalf("the parent's review lacks the subagent's file:\n%s", reason)
	}
}

// The review is written before the turn's usage is read from the rollout.
func TestReviewIsWrittenBeforeTheTurnIsEmitted_Codex(t *testing.T) {
	alignEnv(t)
	t.Setenv(devconfig.EnvFinops, "1")
	const sid = "thr-review-slow"
	fe := driftRepoAt(t, t.TempDir(), sid)
	codexRemindAuth(t, sid, fe, "call-t0", "")
	var started time.Time
	prev := turnEmitter
	t.Cleanup(func() { turnEmitter = prev })
	turnEmitter = func(*Adapter, *log.Logger, HookName, *HookEvent, ...hookflow.TraceActivity) {
		started = time.Now()
		time.Sleep(200 * time.Millisecond)
	}
	var w stampedOut
	RunHook("Stop", strings.NewReader(codexStop(sid, fe, false, "")), &w, log.New(&strings.Builder{}, "", 0))
	if started.IsZero() {
		t.Fatal("the turn was not emitted")
	}
	codexStopReason(t, w.buf.String())
	if len(w.at) == 0 || !w.at[0].Before(started) {
		t.Fatalf("the review was written at %v, the turn emission started at %v", w.at, started)
	}
}

// stampedOut records when each write reached stdout.
type stampedOut struct {
	mu  sync.Mutex
	at  []time.Time
	buf strings.Builder
}

func (w *stampedOut) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.at = append(w.at, time.Now())
	return w.buf.Write(p)
}

// Codex relays an ask as a deny, so an open Q-n asked in this run holds the
// review back until the developer answers.
func TestOpenAskSkipsTheReview_Codex(t *testing.T) {
	alignEnv(t)
	const sid = "thr-review-ask"
	fe := driftRepoAt(t, t.TempDir(), sid)
	codexRemindAuth(t, sid, fe, "call-q0", "")
	if _, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error {
		constraints.OpenAsk(s, constraints.AskRecord{RuleUID: "r-valid", Label: "validation", Method: constraints.MethodJudged, Reason: "q"}, time.Now().UTC())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if out, _ := runHook(t, "Stop", codexStop(sid, fe, false, "")); out != "" {
		t.Fatalf("the review ran while Q-1 was open: %q", out)
	}
}

// serveScript points the hook at a fake core answering by script.
func serveScript(t *testing.T, s fakecore.Script) {
	t.Helper()
	f := fakecore.New(t, s)
	t.Setenv("OPENBOX_BASE_URL", f.URL())
	t.Setenv(devconfig.EnvAPIKeyDirect, fakecore.APIKey())
	workloadKey, err := workloadauth.NormalizePrivateKey(fakecore.WorkloadPrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvWorkloadPrivateKey, workloadKey)
	if p, err := devconfig.WorkloadTokenCachePath(); err == nil {
		_ = os.Remove(p)
	}
}

// A reminder reaches the agent only on a call that goes on. When Core denies
// the call the local gate reminded on, the reminder and its flag are not
// kept, and the agent's next identical patch reminds again instead of
// asking the developer.
func TestReminderOnACallCoreDeniesIsNotKept_Codex(t *testing.T) {
	alignEnv(t)
	const sid = "thr-remind-core-deny"
	fe := driftRepoAt(t, t.TempDir(), sid)
	serveScript(t, fakecore.Script{Default: `{"verdict":"allow"}`,
		Verdicts: map[string]string{"call-cd0": `{"verdict":"block","reason":"not now","policy_id":"cx-pol"}`}})
	seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/auth.ts")
	out, _ := runHook(t, "PreToolUse", codexPreTool(sid, fe, "apply_patch", "call-cd0", patchAuth()))
	if !strings.Contains(out, `"permissionDecision":"deny"`) {
		t.Fatalf("core's deny = %q", out)
	}
	if s, _ := constraints.Load(goalScopeOf(t, sid)); s.Drift.Reminded != nil || s.Run.Flagged != nil {
		t.Fatalf("a denied call kept its reminder: reminded %+v flagged %+v", s.Drift.Reminded, s.Run.Flagged)
	}
	if out, _ := runHook(t, "PreToolUse", codexPreTool(sid, fe, "apply_patch", "call-cd1", patchAuth())); !strings.Contains(out, "ALLOW") {
		t.Fatalf("the retry did not receive a fresh ALLOW: %q", out)
	}
	if s, err := constraints.Load(goalScopeOf(t, sid)); err != nil || len(s.Run.Flagged) != 0 || len(s.Drift.Reminded) != 0 {
		t.Fatalf("fresh pre-action verdict created a legacy reminder: %v", err)
	}
}

// Codex can turn a Stop block's reason into the next prompt. That prompt is
// the review going on: it keeps the run and is not read as the developer's
// intent, and the Stop after it ends the review.
func TestReviewTextSentBackAsAPromptKeepsTheRun_Codex(t *testing.T) {
	alignEnv(t)
	const sid = "thr-review-continuation"
	fe := driftRepoAt(t, t.TempDir(), sid)
	codexRemindAuth(t, sid, fe, "call-c0", "")
	out, _ := runHook(t, "Stop", codexStop(sid, fe, false, ""))
	reason := codexStopReason(t, out)
	before, _ := constraints.Load(goalScopeOf(t, sid))
	runHook(t, "UserPromptSubmit", codexPrompt(sid, reason))
	after, _ := constraints.Load(goalScopeOf(t, sid))
	if after.PendingExtraction != nil || after.PromptRevision != before.PromptRevision || !after.Run.ReviewSent || len(after.Run.Flagged) != 1 {
		t.Fatalf("the review text was taken for a new prompt: pending %+v run %+v", after.PendingExtraction, after.Run)
	}
	if out, _ := runHook(t, "Stop", codexStop(sid, fe, true, "")); out != "" {
		t.Fatalf("the Stop after the review wrote %q", out)
	}
}

// A prompt the core gate answers is still the developer's next prompt: it
// starts a new run.
func TestPromptTheCoreGateAnswersStartsANewRun_Codex(t *testing.T) {
	alignEnv(t)
	const sid = "thr-run-core-prompt"
	fe := driftRepoAt(t, t.TempDir(), sid)
	codexRemindAuth(t, sid, fe, "call-p0", "")
	serveVerdict(t, `{"verdict":"block","reason":"prompt refused","policy_id":"cx-pol"}`)
	if out, _ := runHook(t, "UserPromptSubmit", codexPrompt(sid, "now refactor the billing module")); !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("core did not answer the prompt: %q", out)
	}
	if s, _ := constraints.Load(goalScopeOf(t, sid)); s.Run.Flagged != nil || s.PendingExtraction != nil {
		t.Fatalf("run %+v pending %+v", s.Run, s.PendingExtraction)
	}
}

// A prompt the parent agent wrote for a subagent (Codex fills agent_id from
// the subagent context) is not the developer's: it is not extracted from,
// starts no run, and leaves a re-tell owed to the developer's next prompt.
func TestSubagentPromptIsNotTheDevelopers_Codex(t *testing.T) {
	alignEnv(t)
	const sid = "thr-subagent-prompt"
	fe := driftRepoAt(t, t.TempDir(), sid)
	codexRemindAuth(t, sid, fe, "call-s0", "")
	if _, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error { s.InjectionPending = true; return nil }); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "userpromptsubmit-subagent.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if id, _ := m["agent_id"].(string); id == "" {
		t.Fatal("the fixture carries no agent_id")
	}
	m["session_id"], m["cwd"] = sid, "/tmp"
	payload, _ := json.Marshal(m)
	before, _ := constraints.Load(goalScopeOf(t, sid))
	if out, _ := runHook(t, "UserPromptSubmit", string(payload)); strings.Contains(out, "OpenBox session goal") {
		t.Fatalf("the subagent was told the goal block owed to the developer: %q", out)
	}
	after, _ := constraints.Load(goalScopeOf(t, sid))
	if after.PendingExtraction != nil || after.PromptRevision != before.PromptRevision {
		t.Fatalf("the subagent prompt was queued: %+v", after.PendingExtraction)
	}
	if !reflect.DeepEqual(after.Run, before.Run) || !after.InjectionPending {
		t.Fatalf("the subagent prompt started a run or took the re-tell: run %+v pending %t", after.Run, after.InjectionPending)
	}
}
