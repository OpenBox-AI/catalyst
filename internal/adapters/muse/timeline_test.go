package muse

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
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineHookMalformedInputKeepsUnattributedRefusal(t *testing.T) {
	setHookEnv(t)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))

	stdout, _ := runHook(t, "PreToolUse", "{broken")
	if strings.Count(stdout, "\n") != 1 || !strings.Contains(stdout, `"permissionDecision":"deny"`) {
		t.Fatalf("malformed gated stdout changed: %q", stdout)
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
	if invocation == "" || strings.Join(stages, ",") != "hook.in:parse_error,activity.abort:parse_error,activity.governance:" {
		t.Fatalf("malformed evidence = %v, invocation=%q", stages, invocation)
	}
	g := rows[len(rows)-1].Activity.Governance
	if g.Source != "hook_failure" || g.Applied != "deny" || g.WriteState != "complete" || rows[len(rows)-1].Activity.Execution != "prevented" {
		t.Fatalf("malformed refusal evidence = %+v execution=%q", g, rows[len(rows)-1].Activity.Execution)
	}
}

func TestTimelineHookIdentityFailureRemainsUnattributed(t *testing.T) {
	setHookEnv(t)
	t.Setenv(devconfig.EnvAgentID, "")
	cfg := filepath.Join(t.TempDir(), "dev.json")
	if err := os.WriteFile(cfg, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvConfigPath, cfg)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))

	stdout, _ := runHook(t, "PreToolUse", fixture(t, "pre-tool-use-bash", "timeline-identity"))
	if strings.Count(stdout, "\n") != 1 || !strings.Contains(stdout, `"permissionDecision":"deny"`) {
		t.Fatalf("identity failure stdout changed: %q", stdout)
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Stage != "activity.abort" || rows[0].Outcome != "identity_error" || rows[1].Stage != "activity.governance" {
		t.Fatalf("identity evidence stages changed: %+v", rows)
	}
	if rows[0].HookInvocationID == "" || rows[1].HookInvocationID != rows[0].HookInvocationID || rows[0].SessionRef != "" || rows[1].SessionRef != "" {
		t.Fatal("identity failure parsed or guessed scope, or lost its invocation")
	}
	g := rows[1].Activity.Governance
	if g.Source != "hook_failure" || g.Applied != "deny" || g.WriteState != "complete" || rows[1].Activity.Execution != "prevented" {
		t.Fatalf("identity refusal evidence = %+v execution=%q", g, rows[1].Activity.Execution)
	}
}

func TestTimelineGovernancePerCallHoldUsesObservedAction(t *testing.T) {
	goalEnv(t)
	lmstest.GoalScorer(t, func(action string) string {
		if strings.Contains(action, "src/api/") {
			return "violating"
		}
		return "compliant"
	})
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	const sid = "timeline-per-call"
	root := goalRepo(t, sid)
	call := func(event, id, path string) string {
		out, _ := runHook(t, event, payload(event, sid, root, map[string]any{"tool_name": "write_file", "tool_use_id": id,
			"tool_input": map[string]string{"path": path, "content": "export const x = 1\n"}, "tool_response": "ok"}))
		return out
	}
	call("PreToolUse", "timeline-first-call", "src/login/page.tsx")
	call("PostToolUse", "timeline-first-call", "src/login/page.tsx")

	stdout := call("PreToolUse", "timeline-held-call", "src/api/auth.ts")
	if strings.Count(stdout, "\n") != 1 || !strings.Contains(stdout, `"permissionDecision":"deny"`) || !strings.Contains(stdout, "Goal alignment") {
		t.Fatalf("per-call hold stdout changed: %q", stdout)
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var invocation, sessionRef string
	observed, held, classified := -1, -1, -1
	for i, r := range rows {
		if r.Stage == "activity.observed" && r.Correlation != nil && r.Correlation.ToolCallID == "timeline-held-call" {
			observed, invocation, sessionRef = i, r.HookInvocationID, r.SessionRef
		}
		if invocation == "" || r.HookInvocationID != invocation {
			continue
		}
		if (r.Stage == trace.StagePerCall || r.Stage == "activity.governance") && (r.SessionRef != sessionRef || r.Correlation == nil || r.Correlation.ToolCallID != "timeline-held-call") {
			t.Fatalf("governance evidence lost the action identity: stage %s ref %q correlation %+v", r.Stage, r.SessionRef, r.Correlation)
		}
		if r.Stage == trace.StagePerCall && r.Outcome == "catalyst" && r.Detail["verdict"] == "DENY" {
			classified = i
		}
		if r.Stage == "activity.governance" && r.Activity.Governance.WriteState == "complete" {
			held = i
			if r.Activity.Execution != "prevented" || r.Activity.Governance.Applied != "deny" {
				t.Fatal("per-call hold was not recorded as applied")
			}
		}
	}
	if observed < 0 || classified <= observed || held <= classified || invocation == "" || sessionRef == "" {
		t.Fatalf("per-call evidence order observed=%d held=%d classified=%d invocation=%q ref=%q", observed, held, classified, invocation, sessionRef)
	}
}

func TestTimelineHookUnobservedEventsDrainWithoutRecording(t *testing.T) {
	setHookEnv(t)
	for _, hook := range []string{"PostToolBatch", "Interrupt"} {
		t.Run(hook, func(t *testing.T) {
			dir := t.TempDir()
			t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
			input := bytes.NewBufferString(`{"session_id":"unobserved","private":"payload"}`)
			var out bytes.Buffer
			RunHook(hook, input, &out, log.New(io.Discard, "", 0))
			if input.Len() != 0 || out.Len() != 0 {
				t.Fatalf("unobserved hook drain/return changed: remaining=%d stdout=%q", input.Len(), out.String())
			}
			rows, _, err := trace.Read(dir, nil)
			if err != nil || len(rows) != 0 {
				t.Fatalf("unobserved hook recorded %d rows: %v", len(rows), err)
			}
		})
	}
}

func TestTimelineHookObservationAndMappedAlias(t *testing.T) {
	setHookEnv(t)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	payload, _ := json.Marshal(map[string]any{"session_id": "timeline-native", "cwd": t.TempDir(), "hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "exact-call", "tool_input": map[string]string{"command": "true"}})
	var out bytes.Buffer
	RunHook("PostToolUse", strings.NewReader(string(payload)), &out, log.New(io.Discard, "", 0))
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var observed, mapped, opening *trace.Record
	for i := range rows {
		switch rows[i].Stage {
		case "activity.observed":
			observed = &rows[i]
		case "activity.mapped":
			if rows[i].Activity.Kind == "lifecycle" {
				opening = &rows[i]
			} else {
				mapped = &rows[i]
			}
		}
	}
	if observed == nil || mapped == nil {
		t.Fatal("missing observed action or exact mapped alias")
	}
	if opening == nil || opening.HookInvocationID != observed.HookInvocationID || opening.SessionRef != observed.SessionRef || (opening.Correlation.WireActivityID == "" && opening.EventID == "") {
		t.Fatal("implicit lifecycle opening lost its exact mapped alias")
	}
	if observed.SessionRef == "" || observed.HookInvocationID == "" || observed.HookInvocationID != mapped.HookInvocationID || observed.SessionRef != mapped.SessionRef || mapped.Correlation.ToolCallID != "exact-call" || mapped.Correlation.WireActivityID == "" {
		t.Fatalf("lost identity: observed ref=%q invocation=%q mapped ref=%q invocation=%q tool=%q wire=%q provider=%q", observed.SessionRef, observed.HookInvocationID, mapped.SessionRef, mapped.HookInvocationID, mapped.Correlation.ToolCallID, mapped.Correlation.WireActivityID, mapped.Provider)
	}
}

func TestTimelineHookTurnKeepsScope(t *testing.T) {
	setHookEnv(t)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	payload := map[string]any{"session_id": "timeline-turn", "cwd": t.TempDir(), "hook_event_name": "Stop", "last_assistant_message": "done", "turn_id": "turn-1"}
	start, _ := json.Marshal(map[string]any{"session_id": payload["session_id"], "cwd": payload["cwd"], "hook_event_name": "SessionStart"})
	RunHook("SessionStart", strings.NewReader(string(start)), io.Discard, log.New(io.Discard, "", 0))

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
		if r.Stage == "activity.observed" && r.EventType == "Stop" {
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

type timelineErrorWriter string

func (w timelineErrorWriter) Write(p []byte) (int, error) {
	n := 0
	if w == "partial" {
		n = len(p) / 2
	}
	if w == "full" {
		n = len(p)
	}
	return n, io.ErrClosedPipe
}
func TestTimelineHookRefusalWriteErrorsPreserveBytes(t *testing.T) {
	for _, mode := range []string{"zero", "partial", "full"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
			refuse(HookPreToolUse, timelineErrorWriter(mode), log.New(io.Discard, "", 0), "reason", hookflow.NewTraceActivity("muse", "PreToolUse"))
			rows, _, err := trace.Read(dir, nil)
			if err != nil || len(rows) != 1 {
				t.Fatalf("evidence count=%d err=%v", len(rows), err)
			}
			g := rows[0].Activity.Governance
			state := "failed"
			if mode == "partial" {
				state = "partial"
			}
			if g.Emitted != (mode != "zero") || g.WriteState != state || rows[0].Activity.Execution == "prevented" {
				t.Fatalf("incorrect refusal write evidence: %+v", g)
			}
		})
	}
}

func TestTimelineLocalActivityNormalizesWithoutCloudEligibility(t *testing.T) {
	const (
		localDID     = "did:local:timeline-muse"
		localAgentID = "local-timeline-muse"
		canary       = "timeline-local-muse-canary"
	)
	project := t.TempDir()
	checkout, err := sessionstate.CanonicalCheckout(project)
	if err != nil {
		t.Fatal(err)
	}
	scope := sessionstate.Scope{Provider: provider, AgentID: localAgentID, Checkout: checkout, SessionID: "local-muse-session"}
	if err := scope.Validate(); err != nil {
		t.Fatal(err)
	}
	activity := hookflow.NewTraceActivity(provider, string(HookPostToolUse)).WithScope(scope)
	if activity.SessionID != scope.SessionID || activity.SessionRef == "" {
		t.Fatal("valid local scope did not bind the trace activity")
	}
	activity.Tool = "Bash"
	activity.Correlation = trace.Correlation{ToolCallID: "local-muse-call", TurnID: "local-muse-turn", ThreadID: "local-muse-thread"}
	event := &HookEvent{SessionID: scope.SessionID, Cwd: project, ToolName: "Bash", ToolUseID: activity.Correlation.ToolCallID, TurnID: activity.Correlation.TurnID, ToolResponse: json.RawMessage(`{"output":"` + canary + ` result"}`)}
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
		activityPrivate          bool
	}{
		{name: "captured and redacted", capture: "1", allowContent: true, wantState: "captured", wantRedacted: true},
		{name: "content not ready", capture: "1", allowContent: false, wantState: "not_recorded"},
		{name: "capture disabled", capture: "0", allowContent: true, wantState: "capture_disabled"},
		{name: "invocation private", capture: "1", allowContent: true, activityPrivate: true, wantState: "not_recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(devconfig.EnvContentCapture, tc.capture)
			spool := t.TempDir()
			t.Setenv("OPENBOX_SPOOL_DIR", spool)
			dir := t.TempDir()
			t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
			localActivity := activity
			localActivity.ContentPrivate = tc.activityPrivate
			mapper.recordLocalActivity(HookPostToolUse, event, localActivity, tc.allowContent)
			rows, _, err := trace.Read(dir, nil)
			if err != nil || len(rows) != 1 {
				t.Fatalf("local trace rows=%d err=%v", len(rows), err)
			}
			r := rows[0]
			if r.Stage != "activity.local" || r.SessionRef != activity.SessionRef || r.HookInvocationID != activity.InvocationID || r.Correlation == nil || *r.Correlation != activity.Correlation {
				t.Fatalf("local attribution changed: stage=%q ref=%q invocation=%q correlation=%+v", r.Stage, r.SessionRef, r.HookInvocationID, r.Correlation)
			}
			if r.Activity.Execution != "succeeded" || r.EventID != "" || r.ActivityID != "" || r.Correlation.WireActivityID != "" {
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
