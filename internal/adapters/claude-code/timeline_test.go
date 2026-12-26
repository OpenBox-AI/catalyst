package claudecode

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
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineHookMalformedInputKeepsUnattributedInvocation(t *testing.T) {
	isolateConfig(t)
	t.Setenv(envAgentID, testAgentID)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))

	// PostToolUse gates nothing, so a payload it cannot read leaves stdout
	// empty; a gated event refuses instead (hookfault_conformance_test.go).
	var out bytes.Buffer
	RunHook("PostToolUse", strings.NewReader("{broken"), &out, log.New(io.Discard, "", 0))
	if out.Len() != 0 {
		t.Fatalf("malformed hook stdout changed: %q", out.String())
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
	isolateConfig(t)
	if err := os.WriteFile(DefaultConfigPath(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	payload := preToolPayload("timeline-identity", t.TempDir(), "Bash", "identity-call", map[string]string{"command": "true"})

	var out bytes.Buffer
	RunHook("PreToolUse", strings.NewReader(payload), &out, log.New(io.Discard, "", 0))
	if strings.Count(out.String(), "\n") != 1 || !strings.Contains(out.String(), `"permissionDecision":"deny"`) {
		t.Fatalf("identity failure stdout changed: %q", out.String())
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

func TestTimelineGovernanceWorkflowHoldUsesObservedAction(t *testing.T) {
	alignEnv(t)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	const sid = "timeline-local-deny"
	w := seedAlignment(t, sid)
	out := runHookOut(t, "PreToolUse", w.backendEdit(sid, "timeline-local-call"))
	decision, reason := denyOf(t, out)
	if decision != ccDecisionDeny || !strings.Contains(reason, hookflowtest.OnlyCorrected) {
		t.Fatalf("local deny stdout changed: %q", out)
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
			if r.Correlation == nil || r.Correlation.ToolCallID != "timeline-local-call" {
				t.Fatal("local deny observation lost the tool call")
			}
		}
		if r.Stage == "activity.governance" && r.Activity.Governance.Source == "local_constraints" && r.Activity.Governance.WriteState == "complete" {
			denied = i
			if r.Activity.Execution != "prevented" || r.Activity.Governance.Applied != "deny" {
				t.Fatal("local provider refusal was not recorded as applied")
			}
			if r.HookInvocationID != invocation || r.SessionRef != sessionRef {
				t.Fatal("local deny was attached to a different action")
			}
		}
	}
	if observed < 0 || denied <= observed || invocation == "" || sessionRef == "" {
		t.Fatalf("local evidence order observed=%d denied=%d invocation=%q ref=%q", observed, denied, invocation, sessionRef)
	}
}

func TestTimelineHookObservationAndMappedAlias(t *testing.T) {
	isolateConfig(t)
	t.Setenv(envAgentID, testAgentID)
	t.Setenv("OPENBOX_SPOOL_DIR", t.TempDir())
	t.Setenv("OPENBOX_SESSION_DIR", t.TempDir())
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	payload, _ := json.Marshal(map[string]any{"session_id": "timeline-native", "cwd": t.TempDir(), "hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "exact-call", "tool_input": map[string]string{"command": "true"}})
	var out bytes.Buffer
	RunHook("PostToolUse", strings.NewReader(string(payload)), &out, log.New(io.Discard, "", 0))
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var observed, mapped *trace.Record
	for i := range rows {
		switch rows[i].Stage {
		case "activity.observed":
			observed = &rows[i]
		case "activity.mapped":
			mapped = &rows[i]
		}
	}
	if observed == nil || mapped == nil {
		t.Fatal("missing observed action or exact mapped alias")
	}
	if observed.SessionRef == "" || observed.HookInvocationID == "" || observed.HookInvocationID != mapped.HookInvocationID || observed.SessionRef != mapped.SessionRef || mapped.Correlation.ToolCallID != "exact-call" || mapped.Correlation.WireActivityID == "" {
		t.Fatalf("lost identity: observed ref=%q invocation=%q mapped ref=%q invocation=%q tool=%q wire=%q provider=%q", observed.SessionRef, observed.HookInvocationID, mapped.SessionRef, mapped.HookInvocationID, mapped.Correlation.ToolCallID, mapped.Correlation.WireActivityID, mapped.Provider)
	}
}

func TestTimelineHookTurnKeepsScope(t *testing.T) {
	turnEnv(t, true)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	payload := map[string]any{"session_id": "timeline-turn", "cwd": t.TempDir(), "hook_event_name": "Stop", "last_assistant_message": "done", "turn_id": "turn-1"}
	file := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(file, []byte(usageLine("fixture", 10, 2, false)), 0600); err != nil {
		t.Fatal(err)
	}
	payload["transcript_path"] = file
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
		localDID     = "did:local:timeline-claude"
		localAgentID = "local-timeline-claude"
		canary       = "timeline-local-claude-canary"
	)
	project := t.TempDir()
	checkout, err := sessionstate.CanonicalCheckout(project)
	if err != nil {
		t.Fatal(err)
	}
	scope := sessionstate.Scope{Provider: provider, AgentID: localAgentID, Checkout: checkout, SessionID: "local-claude-session"}
	if err := scope.Validate(); err != nil {
		t.Fatal(err)
	}
	activity := hookflow.NewTraceActivity(provider, string(HookPreToolUse)).WithScope(scope)
	if activity.SessionID != scope.SessionID || activity.SessionRef == "" {
		t.Fatal("valid local scope did not bind the trace activity")
	}
	activity.Tool = "Bash"
	activity.Correlation = trace.Correlation{ToolCallID: "local-claude-call", TurnID: "local-claude-turn", ThreadID: "local-claude-thread"}
	event := &HookEvent{SessionID: scope.SessionID, Cwd: project, ToolName: "Bash", ToolUseID: activity.Correlation.ToolCallID, ToolInput: json.RawMessage(`{"command":"` + canary + `"}`)}
	mapper := NewMapper(Identity{DeveloperDID: localDID})
	mapper.CaptureContent = true
	mapper.RedactContent = func(value string) string { return strings.ReplaceAll(value, canary, "[redacted]") }
	if _, ok := mapper.Map(HookPreToolUse, event); ok {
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
			localMapper.recordLocalActivity(HookPreToolUse, event, localActivity, tc.allowContent)
			rows, _, err := trace.Read(dir, nil)
			if err != nil || len(rows) != 1 {
				t.Fatalf("local trace rows=%d err=%v", len(rows), err)
			}
			r := rows[0]
			if r.Stage != "activity.local" || r.SessionRef != activity.SessionRef || r.HookInvocationID != activity.InvocationID || r.Correlation == nil || *r.Correlation != activity.Correlation {
				t.Fatalf("local attribution changed: stage=%q ref=%q invocation=%q correlation=%+v", r.Stage, r.SessionRef, r.HookInvocationID, r.Correlation)
			}
			if r.Activity.Execution != "not_observed" || r.EventID != "" || r.ActivityID != "" || r.Correlation.WireActivityID != "" {
				t.Fatalf("local observation/aliases changed: execution=%q event=%q activity=%q wire=%q", r.Activity.Execution, r.EventID, r.ActivityID, r.Correlation.WireActivityID)
			}
			if got := r.Activity.Content["input"].State; got != tc.wantState {
				t.Fatalf("input availability=%q, want %q", got, tc.wantState)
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
