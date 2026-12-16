package codex

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/launchcontext"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineHookMalformedInputKeepsUnattributedInvocation(t *testing.T) {
	setHookEnv(t)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))

	// PostToolUse gates nothing, so a payload it cannot read leaves stdout
	// empty; a gated event refuses instead (hookfault_conformance_test.go).
	stdout, _ := runHook(t, "PostToolUse", "{broken")
	if stdout != "" {
		t.Fatalf("malformed hook stdout changed: %q", stdout)
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var invocation string
	stages := []string{}
	for _, r := range rows {
		if r.HookInvocationID == "" {
			continue
		}
		if invocation == "" {
			invocation = r.HookInvocationID
		}
		if r.HookInvocationID != invocation || r.SessionRef != "" {
			t.Fatal("malformed input crossed invocations or guessed a scope")
		}
		stages = append(stages, r.Stage+":"+r.Outcome)
	}
	if invocation == "" || strings.Join(stages, ",") != "hook.in:parse_error,activity.abort:parse_error" {
		t.Fatalf("malformed evidence = %v, invocation=%q", stages, invocation)
	}
}

func TestTimelineHookIdentityFailureLinksParsedDenial(t *testing.T) {
	unidentifiedInstall(t, "{broken")
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	payload := codexPreTool("timeline-identity", t.TempDir(), "Bash", "identity-call", map[string]string{"command": "true"})

	stdout, _ := runHook(t, "PreToolUse", payload)
	if strings.Count(stdout, "\n") != 1 || !strings.Contains(stdout, `"permissionDecision":"deny"`) {
		t.Fatalf("identity failure stdout changed: %q", stdout)
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var invocation, sessionRef string
	abort, observed, denied := -1, -1, -1
	for i, r := range rows {
		if r.Stage == "activity.abort" && r.Outcome == "identity_error" {
			abort, invocation = i, r.HookInvocationID
			if r.SessionRef != "" {
				t.Fatal("identity abort guessed scope before parsing")
			}
		}
		if r.Stage == "activity.observed" {
			observed, sessionRef = i, r.SessionRef
			if r.Correlation == nil || r.Correlation.ToolCallID != "identity-call" {
				t.Fatal("parsed identity denial lost the current tool call")
			}
		}
		if r.Stage == "activity.governance" && r.Activity.Governance.Source == "identity" {
			denied = i
			if r.Activity.Execution != "prevented" || r.Activity.Governance.WriteState != "complete" {
				t.Fatal("completed identity refusal did not record prevention")
			}
		}
	}
	if abort < 0 || observed <= abort || denied <= observed || invocation == "" || sessionRef == "" {
		t.Fatalf("identity evidence order abort=%d observed=%d denied=%d invocation=%q ref=%q", abort, observed, denied, invocation, sessionRef)
	}
	for _, r := range rows[observed : denied+1] {
		if r.HookInvocationID != "" && (r.HookInvocationID != invocation || r.SessionRef != sessionRef) {
			t.Fatal("parsed identity denial lost exact invocation scope")
		}
	}
}

func TestTimelineGovernanceStandaloneSafetyDenialUsesObservedAction(t *testing.T) {
	standaloneHookEnv(t)
	// The first action after a worktree switch can be refused before local
	// evaluation, including when goal checks are disabled.
	t.Setenv(devconfig.EnvLocalConstraints, "false")
	pinned, err := hookflow.GoalScopeFor(provider, "timeline-safety", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	payload := safetyBash("timeline-safety", t.TempDir(), "openbox safety set off", "timeline-safety-call")

	stdout, _ := runHook(t, "PreToolUse", payload)
	if d, reason, _ := parsePreToolUse(t, []byte(stdout)); d != codexDecisionDeny || !strings.Contains(reason, "self-protection/session-commands") {
		t.Fatalf("standalone safety stdout changed: %q", stdout)
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var invocation, sessionRef string
	observed, denied := -1, -1
	for i, r := range rows {
		if r.Stage == "activity.observed" {
			observed, invocation, sessionRef = i, r.HookInvocationID, r.SessionRef
			if r.Correlation == nil || r.Correlation.ToolCallID != "timeline-safety-call" {
				t.Fatal("safety observation lost the tool call")
			}
		}
		if r.Activity != nil && r.Activity.Execution == "prevented" {
			denied = i
			if r.HookInvocationID != invocation || r.SessionRef != sessionRef || r.Activity.Governance == nil || r.Activity.Governance.WriteState != "complete" {
				t.Fatal("completed refusal lost its observed invocation")
			}
		}
	}
	if observed < 0 || denied <= observed || invocation == "" || sessionRef == "" || pinned.Key() == "" {
		t.Fatalf("safety evidence order observed=%d denied=%d invocation=%q ref=%q", observed, denied, invocation, sessionRef)
	}
}

func TestTimelineGovernanceCloudDenyUsesObservedAction(t *testing.T) {
	gateEnv(t)
	srv := serveVerdictServer(t, `{"verdict":"block","reason":"policy violation","policy_id":"timeline-block"}`)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	payload := codexPreTool("timeline-cloud-deny", t.TempDir(), "Bash", "timeline-cloud-call", map[string]string{"command": "true"})

	stdout, _ := runHook(t, "PreToolUse", payload)
	if !strings.Contains(stdout, `"permissionDecision":"deny"`) || srv.V3EvaluateAttempts() == 0 {
		t.Fatalf("cloud deny stdout/evaluation changed: stdout=%q evaluations=%d", stdout, srv.V3EvaluateAttempts())
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var invocation, sessionRef string
	observed, denied := -1, -1
	for i, r := range rows {
		if r.Stage == "activity.observed" {
			observed, invocation, sessionRef = i, r.HookInvocationID, r.SessionRef
			if r.Correlation == nil || r.Correlation.ToolCallID != "timeline-cloud-call" {
				t.Fatal("cloud observation lost the tool call")
			}
		}
		if r.Stage == "activity.governance" && r.Activity.Governance.Source == "evaluate" {
			denied = i
			g := r.Activity.Governance
			if g.Verdict != "BLOCK" || g.Applied != "deny" || g.WriteState != "complete" || r.Activity.Execution != "prevented" {
				t.Fatalf("cloud deny evidence = %+v execution=%q", g, r.Activity.Execution)
			}
			if r.HookInvocationID != invocation || r.SessionRef != sessionRef {
				t.Fatal("cloud deny was attached to a different action")
			}
		}
	}
	if observed < 0 || denied <= observed || invocation == "" || sessionRef == "" {
		t.Fatalf("cloud evidence order observed=%d denied=%d invocation=%q ref=%q", observed, denied, invocation, sessionRef)
	}
}

func TestTimelineGovernanceCloudHaltReplayUsesCurrentAction(t *testing.T) {
	gateEnv(t)
	srv := serveVerdictServer(t, `{"verdict":"halt","reason":"policy violation","policy_id":"timeline-policy"}`)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	cwd := t.TempDir()
	tool := func(callID string) string {
		return codexPreTool("timeline-replay", cwd, "Bash", callID, map[string]string{"command": "true"})
	}
	promptBytes, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "timeline-replay", "cwd": cwd,
		"turn_id": "original-turn", "prompt": "continue the task"})

	first, _ := runHook(t, "UserPromptSubmit", string(promptBytes))
	if !strings.Contains(first, `"decision":"block"`) {
		t.Fatalf("cloud halt stdout changed: %q", first)
	}
	haltInfo, halted := hookflow.SessionHalted("timeline-replay")
	if !halted {
		t.Fatal("cloud HALT did not establish the replay precondition")
	}
	if haltInfo.PolicyID != "timeline-policy" || haltInfo.TS == "" || haltInfo.Cause != "" {
		t.Fatalf("persisted HALT origin facts changed: %+v", haltInfo)
	}
	before := srv.V3EvaluateAttempts()
	second, _ := runHook(t, "PreToolUse", tool("current-call"))
	if !strings.Contains(second, `"permissionDecision":"deny"`) || srv.V3EvaluateAttempts() != before {
		t.Fatalf("halt replay stdout/round trip changed: stdout=%q evaluations=%d before=%d", second, srv.V3EvaluateAttempts(), before)
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var currentInvocation, sessionRef string
	observed, governed, replayed := -1, -1, -1
	for i, r := range rows {
		if r.Stage == "activity.observed" && r.Correlation != nil && r.Correlation.ToolCallID == "current-call" {
			observed, currentInvocation, sessionRef = i, r.HookInvocationID, r.SessionRef
		}
		if currentInvocation != "" && r.HookInvocationID == currentInvocation && r.Stage == "activity.governance" {
			governed = i
			g := r.Activity.Governance
			if g.Source != "session-halt" || g.Verdict != "HALT" || g.Applied != "deny" || r.Activity.Execution != "prevented" {
				t.Fatalf("replayed governance = %+v execution=%q", g, r.Activity.Execution)
			}
		}
		if currentInvocation != "" && r.HookInvocationID == currentInvocation && r.Stage == "activity.replay" {
			replayed = i
			if r.Detail["policy_id"] != haltInfo.PolicyID || r.Detail["latched_at"] != haltInfo.TS || r.Detail["cause"] != haltInfo.Cause {
				t.Fatalf("replay lost or confused the original halt origin: %+v", r.Detail)
			}
			if r.Correlation == nil || r.Correlation.ToolCallID != "current-call" {
				t.Fatal("replay used the original invocation instead of the current action")
			}
		}
	}
	if observed < 0 || governed <= observed || replayed <= governed || currentInvocation == "" || sessionRef == "" {
		t.Fatalf("replay evidence order observed=%d governed=%d replayed=%d invocation=%q ref=%q", observed, governed, replayed, currentInvocation, sessionRef)
	}
}

func TestTimelineHookBindsScopedLaunchWithoutLegacyPin(t *testing.T) {
	setHookEnv(t)
	traceDir := t.TempDir()
	restore := trace.SetDefault(&trace.Writer{Dir: traceDir})
	defer restore()
	dir := t.TempDir()
	other := t.TempDir()
	checkout, _ := sessionstate.CanonicalCheckout(dir)
	scope := sessionstate.Scope{Provider: provider, AgentID: devconfig.ResolveAgentID(), Checkout: checkout, SessionID: "same-native"}
	if _, err := hookflow.GoalScopeFor(provider, scope.SessionID, other); err != nil {
		t.Fatal(err)
	}
	store, err := launchcontext.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	identityDir, _ := devconfig.IdentityDirFor("codex")
	if store.Dir != filepath.Join(identityDir, "launch-contexts") {
		t.Fatal("registry escaped provider identity root")
	}
	token, _, err := store.Create(scope)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(launchcontext.Env, token)
	payload, _ := json.Marshal(map[string]any{"session_id": scope.SessionID, "cwd": dir, "hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "call-1", "tool_response": ""})
	runHook(t, "PostToolUse", string(payload))
	resolved, err := store.Resolve(token)
	if err != nil || resolved.Reference(scope.SessionID) != "sref1_"+scope.Key() {
		t.Fatal("hook did not establish exact launch binding")
	}
	// Later execution directories cannot move the logical session.
	payload, _ = json.Marshal(map[string]any{"session_id": scope.SessionID, "cwd": other, "hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "call-2"})
	runHook(t, "PostToolUse", string(payload))
	rows, _, err := trace.Read(traceDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	observed := 0
	for _, r := range rows {
		if r.Stage == "activity.observed" {
			observed++
			if r.SessionRef != "sref1_"+scope.Key() || r.HookInvocationID == "" {
				t.Fatal("wrong scope on hook evidence")
			}
		}
	}
	if observed != 2 {
		t.Fatalf("got %d action observations", observed)
	}
	entries, _ := os.ReadDir(traceDir)
	for _, e := range entries {
		if !e.IsDir() {
			b, _ := os.ReadFile(filepath.Join(traceDir, e.Name()))
			if strings.Contains(string(b), token) {
				t.Fatal("launch capability leaked into trace")
			}
		}
	}
}

func TestTimelineHookTurnKeepsScope(t *testing.T) {
	setHookEnv(t)
	t.Setenv("OPENBOX_FINOPS", "1")
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	payload := map[string]any{"session_id": "timeline-turn", "cwd": t.TempDir(), "hook_event_name": "Stop", "last_assistant_message": "done", "turn_id": "turn-1"}
	payload["transcript_path"] = writeRollout(t, rolloutLineJSON(10, 2, 0, 12, "fixture"))
	raw, _ := json.Marshal(payload)
	var out bytes.Buffer
	RunHook("Stop", strings.NewReader(string(raw)), &out, log.New(io.Discard, "", 0))
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var observed *trace.Record
	models := []trace.Record{}
	for i := range rows {
		r := rows[i]
		if r.Stage == "activity.observed" {
			observed = &rows[i]
		}
		if r.Stage == "activity.mapped" && r.Activity.Kind == "model" {
			models = append(models, r)
		}
	}
	if observed == nil || observed.SessionRef == "" || len(models) != 2 {
		t.Fatalf("missing scoped turn: observed=%v model rows=%d", observed != nil, len(models))
	}
	for _, r := range models {
		if r.SessionRef != observed.SessionRef || r.HookInvocationID != observed.HookInvocationID || (r.Activity.Usage != nil && r.Activity.Usage.Scope != "turn") {
			t.Fatal("turn misattributed or reclassified as call usage")
		}
	}
}

func TestTimelineLocalActivityNormalizesWithoutCloudEligibility(t *testing.T) {
	const (
		localDID     = "did:local:timeline-codex"
		localAgentID = "local-timeline-codex"
		canary       = "timeline-local-codex-canary"
	)
	project := t.TempDir()
	checkout, err := sessionstate.CanonicalCheckout(project)
	if err != nil {
		t.Fatal(err)
	}
	scope := sessionstate.Scope{Provider: provider, AgentID: localAgentID, Checkout: checkout, SessionID: "local-codex-session"}
	if err := scope.Validate(); err != nil {
		t.Fatal(err)
	}
	activity := hookflow.NewTraceActivity(provider, string(HookPostToolUse)).WithScope(scope)
	if activity.SessionID != scope.SessionID || activity.SessionRef == "" {
		t.Fatal("valid local scope did not bind the trace activity")
	}
	activity.Tool = "Bash"
	activity.Correlation = trace.Correlation{ToolCallID: "local-codex-call", TurnID: "local-codex-turn", ThreadID: "local-codex-thread"}
	event := &HookEvent{SessionID: scope.SessionID, Cwd: project, ToolName: "Bash", ToolUseID: activity.Correlation.ToolCallID, TurnID: activity.Correlation.TurnID, ToolResponse: json.RawMessage(`"` + canary + ` result"`)}
	mapper := NewMapper(Identity{DeveloperDID: localDID})
	mapper.CaptureContent = true
	mapper.RedactContent = func(value string) string { return strings.ReplaceAll(value, canary, "[redacted]") }
	if _, ok := mapper.Map(HookPostToolUse, event); ok {
		t.Fatal("did:local became eligible for cloud mapping")
	}

	for _, tc := range []struct {
		name, capture, wantState string
		allowContent             bool
		wantRedacted             bool
		safetyPrivate            bool
		activityPrivate          bool
	}{
		{name: "captured and redacted", capture: "1", allowContent: true, wantState: "captured", wantRedacted: true},
		{name: "content not ready", capture: "1", allowContent: false, wantState: "not_recorded"},
		{name: "capture disabled", capture: "0", allowContent: true, wantState: "capture_disabled"},
		{name: "safety private", capture: "1", allowContent: true, safetyPrivate: true, wantState: "not_recorded"},
		{name: "invocation private", capture: "1", allowContent: true, activityPrivate: true, wantState: "not_recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(devconfig.EnvContentCapture, tc.capture)
			spool := t.TempDir()
			t.Setenv("OPENBOX_SPOOL_DIR", spool)
			dir := t.TempDir()
			t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
			localMapper, localActivity := mapper, activity
			localMapper.SafetyPrivate = tc.safetyPrivate
			localActivity.ContentPrivate = tc.activityPrivate
			localMapper.recordLocalActivity(HookPostToolUse, event, localActivity, tc.allowContent)
			rows, _, err := trace.Read(dir, nil)
			if err != nil || len(rows) != 1 {
				t.Fatalf("local trace rows=%d err=%v", len(rows), err)
			}
			r := rows[0]
			if r.Stage != "activity.local" || r.SessionRef != activity.SessionRef || r.HookInvocationID != activity.InvocationID || r.Correlation == nil || *r.Correlation != activity.Correlation {
				t.Fatalf("local attribution changed: stage=%q ref=%q invocation=%q correlation=%+v", r.Stage, r.SessionRef, r.HookInvocationID, r.Correlation)
			}
			if r.Activity.Execution != "result_received" || r.EventID != "" || r.ActivityID != "" || r.Correlation.WireActivityID != "" {
				t.Fatalf("local result/aliases changed: execution=%q event=%q activity=%q wire=%q", r.Activity.Execution, r.EventID, r.ActivityID, r.Correlation.WireActivityID)
			}
			if got := r.Activity.Content["output"].State; got != tc.wantState {
				t.Fatalf("output availability=%q, want %q", got, tc.wantState)
			}
			detail, _ := json.Marshal(r.Detail)
			if bytes.Contains(detail, []byte(canary)) || tc.wantRedacted != bytes.Contains(detail, []byte("[redacted]")) {
				t.Fatalf("local content privacy changed: redacted=%t canary=%t", bytes.Contains(detail, []byte("[redacted]")), bytes.Contains(detail, []byte(canary)))
			}
			entries, err := os.ReadDir(spool)
			if err != nil || len(entries) != 0 {
				t.Fatalf("local normalization wrote cloud spool: entries=%d err=%v", len(entries), err)
			}
		})
	}
}
