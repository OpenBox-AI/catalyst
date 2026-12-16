package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineGovernanceReplyWrites(t *testing.T) {
	for _, source := range []string{"safety", "org"} {
		t.Run(source, func(t *testing.T) {
			goalEnv(t, true)
			dir := withTraceDir(t)
			scope := testScope(t, "native", t.TempDir())
			a := NewTraceActivity(scope.Provider, "UserPromptSubmit").WithScope(scope)
			logger := log.New(io.Discard, "", 0)
			for _, out := range []io.Writer{timelineShortWriter{}, &bytes.Buffer{}} {
				var handled bool
				if source == "safety" {
					handled = safetyReply(out, logger, ReplyInput{Activity: a, Contract: reasonContract{}, Scope: scope, SessionRef: "native", Prompt: "ack S-1 wrong private text"})
				} else {
					handled = OrgAck(WithTraceActivity(context.Background(), a), out, logger, reasonContract{}, Evaluator{}, &OrgGate{Scope: scope}, "native", "ack O-1 wrong private text")
				}
				if !handled {
					t.Fatal("reply ownership changed")
				}
			}
			rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == "activity.governance" })
			if err != nil || len(rows) != 2 {
				t.Fatalf("missing reply evidence: %d %v", len(rows), err)
			}
			for i, r := range rows {
				g := r.Activity.Governance
				if g.Verdict != "consumed" || r.Activity.Execution == "prevented" || r.HookInvocationID != a.InvocationID || r.SessionRef != a.SessionRef {
					t.Fatal("reply confused with tool prevention or lost its scope")
				}
				if (g.WriteState == "complete") != (i == 1) {
					t.Fatal("partial reply claimed complete")
				}
			}
		})
	}
}

func TestTimelineGovernanceLocalAndSafetyWriteEvidence(t *testing.T) {
	for _, source := range []string{"local", "safety"} {
		t.Run(source, func(t *testing.T) {
			dir := withTraceDir(t)
			action := sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir(), SessionID: "native"}
			evaluated := action
			evaluated.Checkout = t.TempDir()
			a := NewTraceActivity("codex", "PreToolUse").WithScope(action).ForEvaluation(evaluated)
			logger := log.New(io.Discard, "", 0)
			for _, w := range []io.Writer{timelineShortWriter{}, &bytes.Buffer{}} {
				if source == "local" {
					localDenyWritten(w, logger, reasonContract{}, "native", "private reason", "constraint", nil, a)
				} else {
					writeSafetyLine(w, logger, SafetyInput{Activity: a, Contract: reasonContract{}}, DecisionDeny, "private reason", Notice{})
				}
			}
			rows, _, err := trace.Read(dir, nil)
			if err != nil || len(rows) != 2 {
				t.Fatalf("records %d: %v", len(rows), err)
			}
			for i, r := range rows {
				if r.SessionRef != "sref1_"+action.Key() || r.Activity.Governance.EvaluatedSessionRef != "sref1_"+evaluated.Key() {
					t.Fatal("evaluation relabelled the action")
				}
				if (r.Activity.Execution == "prevented") != (i == 1) {
					t.Fatal("partial write claimed prevention")
				}
			}
		})
	}
}

func TestTimelineGovernanceAcknowledgementIsConsumption(t *testing.T) {
	dir := withTraceDir(t)
	a := NewTraceActivity("codex", "UserPromptSubmit")
	var out bytes.Buffer
	if !writeAckLine(&out, log.New(io.Discard, "", 0), reasonContract{}, "native", "drift", "once", "acknowledged", a) {
		t.Fatal("ack was not written")
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.Activity != nil && r.Activity.Governance != nil {
			found = true
			if r.Activity.Governance.Verdict != "consumed" || r.Activity.Execution == "prevented" {
				t.Fatal("prompt consumption claimed tool prevention")
			}
		}
	}
	if !found {
		t.Fatal("missing prompt consumption evidence")
	}
}

func TestTimelineGovernanceLocalAckWrapperForwardsInvocation(t *testing.T) {
	goalEnv(t, true)
	dir := withTraceDir(t)
	scope := testScope(t, "native", t.TempDir())
	a := NewTraceActivity("codex", "UserPromptSubmit").WithScope(scope)
	var out bytes.Buffer
	if !LocalAck(&out, log.New(io.Discard, "", 0), reasonContract{}, scope, "continue Q-999", a) {
		t.Fatal("reply not consumed")
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Stage == "activity.governance" && r.HookInvocationID == a.InvocationID {
			return
		}
	}
	t.Fatal("wrapper lost invocation")
}

type timelineShortWriter struct{}

func (timelineShortWriter) Write(p []byte) (int, error) { return len(p) / 2, nil }

func TestTimelineGovernanceAskAndPartialWritesDoNotProvePrevention(t *testing.T) {
	for _, tc := range []struct {
		name    string
		verdict client.Verdict
		out     io.Writer
	}{
		{"ask", client.VerdictRequireApproval, &bytes.Buffer{}},
		{"short", client.VerdictBlock, timelineShortWriter{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := withTraceDir(t)
			a := NewTraceActivity("claude-code", "PreToolUse")
			d := decision.Decision{Evaluation: client.Evaluation{Verdict: tc.verdict}, Source: "local"}
			a.Governance(d, ApplyDecision(tc.out, d, false, nil, reasonContract{}))
			rows, _, err := trace.Read(dir, nil)
			if err != nil || len(rows) != 1 {
				t.Fatal("missing governance")
			}
			if rows[0].Activity.Execution == "prevented" {
				t.Fatal("unproven prevention")
			}
		})
	}
}

func TestTimelineGovernanceRequiresAppliedDenial(t *testing.T) {
	t.Setenv(devconfig.EnvContentCapture, "false")
	dir := withTraceDir(t)
	a := NewTraceActivity("codex", "PreToolUse").WithScope(sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir(), SessionID: "native"})
	dec := decision.Decision{Evaluation: client.Evaluation{Verdict: client.VerdictBlock, Reason: "private-reason-canary"}, Source: "local"}
	a.Governance(dec, ApplyDecision(nil, dec, false, nil, reasonContract{}))
	var out bytes.Buffer
	a.Governance(dec, ApplyDecision(&out, dec, false, nil, reasonContract{}))
	rows, _, err := trace.Read(dir, nil)
	if err != nil || len(rows) != 2 {
		t.Fatalf("records: %d %v", len(rows), err)
	}
	for i, r := range rows {
		if r.HookInvocationID != a.InvocationID || r.SessionRef != a.SessionRef || r.Activity.Governance == nil {
			t.Fatal("lost exact governance link")
		}
		g := r.Activity.Governance
		if !g.Refused || g.Emitted != (i == 1) || (r.Activity.Execution == "prevented") != (i == 1) {
			t.Fatalf("verdict was mistaken for applied denial: %+v", r.Activity)
		}
		b, _ := json.Marshal(r)
		if strings.Contains(string(b), "private-reason-canary") {
			t.Fatal("reason leaked into structural evidence")
		}
	}
}

func TestTimelineHookConcurrentIdentity(t *testing.T) {
	dir := withTraceDir(t)
	scope := sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir(), SessionID: "same-session"}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := NewTraceActivity("codex", "PreToolUse")
			c = c.WithScope(scope)
			c.Emit(trace.Record{Stage: "activity.observed"})
		}()
	}
	wg.Wait()
	rows, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, r := range rows {
		if r.SessionRef != "sref1_"+scope.Key() || r.HookInvocationID == "" || ids[r.HookInvocationID] {
			t.Fatal("crossed or missing invocation identity")
		}
		ids[r.HookInvocationID] = true
	}
	if len(ids) != 16 {
		t.Fatalf("got %d invocations", len(ids))
	}
}

func TestTimelineHookScopeDoesNotGuess(t *testing.T) {
	c := NewTraceActivity("codex", "PreToolUse")
	c = c.WithScope(sessionstate.Scope{Provider: "codex", SessionID: "raw-id-only"})
	if c.SessionRef != "" {
		t.Fatal("incomplete scope was attributed")
	}
}

func TestTimelineHookStructuralObservationHasNoContent(t *testing.T) {
	dir := withTraceDir(t)
	c := NewTraceActivity("codex", "PreToolUse")
	c.Tool = "not a structural label; private-canary"
	c.Emit(trace.Record{Stage: "activity.observed"})
	rows, _, err := trace.Read(dir, nil)
	if err != nil || len(rows) != 1 {
		t.Fatalf("read %v", err)
	}
	b, _ := json.Marshal(rows[0])
	if strings.Contains(string(b), "private-canary") {
		t.Fatal("unvalidated tool content leaked")
	}
}

func TestTimelineHookParseFailureKeepsInvocation(t *testing.T) {
	dir := withTraceDir(t)
	a := NewTraceActivity("codex", "PreToolUse")
	_, err := ReadHookEvent("codex", "PreToolUse", strings.NewReader("{broken"), func(e *struct{ SessionID string }) string { return e.SessionID }, a)
	if err == nil {
		t.Fatal("parse accepted")
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil || len(rows) != 2 {
		t.Fatal("missing parse diagnostic")
	}
	r := rows[0]
	if r.HookInvocationID != a.InvocationID || r.SessionRef != "" || r.Outcome != "parse_error" {
		t.Fatal("parse failure guessed scope or lost invocation")
	}
	if rows[1].Stage != "activity.abort" || rows[1].HookInvocationID != a.InvocationID || rows[1].SessionRef != "" {
		t.Fatal("missing unattributed abort")
	}
}

// A writer can report delivered bytes and an error together.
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
func TestTimelineGovernanceWriteErrorsPreserveBytes(t *testing.T) {
	for _, mode := range []string{"zero", "partial", "full"} {
		t.Run(mode, func(t *testing.T) {
			dir := withTraceDir(t)
			a := NewTraceActivity("codex", "PreToolUse")
			dec := decision.Decision{Evaluation: client.Evaluation{Verdict: client.VerdictBlock}}
			result := ApplyDecision(timelineErrorWriter(mode), dec, false, nil, reasonContract{})
			if result.Emitted || result.Decision != "" {
				t.Fatal("legacy write-error result changed")
			}
			a.Governance(dec, result)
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
				t.Fatalf("incorrect write evidence: %+v", g)
			}
		})
	}
}

func TestTimelineHookScopeCollisionsStaySeparate(t *testing.T) {
	dir := withTraceDir(t)
	checkout := t.TempDir()
	other := t.TempDir()
	expected := map[string]string{}
	var wg sync.WaitGroup
	for _, provider := range []string{"claude-code", "codex", "muse"} {
		for _, scope := range []sessionstate.Scope{
			{Provider: provider, AgentID: "agent-one", Checkout: checkout, SessionID: "same-native"},
			{Provider: provider, AgentID: "agent-two", Checkout: checkout, SessionID: "same-native"},
			{Provider: provider, AgentID: "agent-one", Checkout: other, SessionID: "same-native"},
		} {
			a := NewTraceActivity(provider, "PostToolUse").WithScope(scope)
			expected[a.InvocationID] = a.SessionRef
			wg.Add(1)
			go func() {
				defer wg.Done()
				ev := client.DevEvent{EventID: "same-event", SessionID: "same-native", EventType: client.EventToolResult, Tool: client.Tool{Name: provider}, Content: &client.Content{ToolOutput: "private-output"}}
				r := EventActivity(WithTraceActivity(context.Background(), a), ev, "hook", false)
				trace.Emit(r)
			}()
		}
	}
	wg.Wait()
	rows, _, err := trace.Read(dir, nil)
	if err != nil || len(rows) != len(expected) {
		t.Fatalf("records=%d err=%v", len(rows), err)
	}
	refs := map[string]bool{}
	for _, r := range rows {
		if r.SessionRef == "" || r.SessionRef != expected[r.HookInvocationID] || refs[r.SessionRef] {
			t.Fatal("scope collision")
		}
		refs[r.SessionRef] = true
		raw, _ := json.Marshal(r)
		if strings.Contains(string(raw), "private-output") {
			t.Fatal("scope collision exposed disabled content")
		}
	}
}

func TestTimelineGovernanceReasonAvailability(t *testing.T) {
	for _, mode := range []string{"captured", "capture_disabled", "private", "unscoped"} {
		t.Run(mode, func(t *testing.T) {
			goalEnv(t, true)
			t.Setenv(devconfig.EnvContentCapture, "true")
			if mode == "capture_disabled" {
				t.Setenv(devconfig.EnvContentCapture, "false")
			}
			dir := withTraceDir(t)
			a := NewTraceActivity("codex", "PreToolUse")
			if mode != "unscoped" {
				a = a.WithScope(sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir(), SessionID: "native"})
			}
			a.ContentPrivate = mode == "private"
			trace.SetRedactor(func(s string) string { return strings.ReplaceAll(s, "reason-canary", "[redacted]") })
			t.Cleanup(func() {
				redactor := decision.NewRedactor()
				trace.SetRedactor(func(s string) string { v, _, _ := redactor.RedactText(s); return v })
			})
			dec := decision.Decision{Evaluation: client.Evaluation{Verdict: client.VerdictBlock, Reason: "blocked reason-canary"}, Source: "local"}
			a.Governance(dec, ApplyDecision(timelineErrorWriter("zero"), dec, false, nil, reasonContract{}))
			localDenyWritten(timelineErrorWriter("zero"), log.New(io.Discard, "", 0), reasonContract{}, "native", dec.Evaluation.Reason, "constraint", nil, a)
			ApplyAsk(timelineErrorWriter("zero"), Ask{ID: "Q-1", Reason: dec.Evaluation.Reason}, reasonContract{}, a)
			rows, _, err := trace.Read(dir, nil)
			if err != nil || len(rows) != 3 {
				t.Fatalf("rows=%d err=%v", len(rows), err)
			}
			want := mode
			if mode == "private" || mode == "unscoped" {
				want = "not_recorded"
			}
			for _, r := range rows {
				if r.Activity.Content["reason"].State != want {
					t.Fatalf("reason state=%s want=%s", r.Activity.Content["reason"].State, want)
				}
				raw, _ := json.Marshal(r)
				if strings.Contains(string(raw), "reason-canary") {
					t.Fatal("unredacted reason retained")
				}
				if strings.Contains(string(raw), "blocked [redacted]") != (mode == "captured") {
					t.Fatal("reason capture eligibility changed")
				}
				if r.Activity.Governance.Emitted || r.Activity.Execution == "prevented" {
					t.Fatal("reason was mistaken for delivered instructions")
				}
			}
		})
	}
}

func TestTimelineGovernanceEmptyReason(t *testing.T) {
	for _, capture := range []string{"true", "false"} {
		t.Run(capture, func(t *testing.T) {
			goalEnv(t, true)
			t.Setenv(devconfig.EnvContentCapture, capture)
			dir := withTraceDir(t)
			a := NewTraceActivity("codex", "PreToolUse").WithScope(sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir(), SessionID: "native"})
			a.AppliedGovernance("allow", "local", ApplyResult{}, "")
			a.Governance(decision.Decision{Evaluation: client.Evaluation{Verdict: client.VerdictAllow}}, ApplyResult{})
			rows, _, err := trace.Read(dir, nil)
			if err != nil || len(rows) != 2 {
				t.Fatalf("rows=%d err=%v", len(rows), err)
			}
			var fields map[string]map[string]trace.ContentField
			raw, _ := json.Marshal(rows[0].Detail)
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			field := fields["content"]["reason"]
			want := "capture_disabled"
			if capture == "true" {
				want = "captured"
			}
			if field.State != want || field.Bytes == nil || *field.Bytes != 0 {
				t.Fatalf("empty reason = %+v", field)
			}
			if capture == "true" && (field.Value == nil || *field.Value != "") {
				t.Fatal("captured empty value lost")
			}
			if capture == "false" && field.Value != nil {
				t.Fatal("disabled empty value retained")
			}
			if rows[1].Activity.Content["reason"].State != "not_recorded" {
				t.Fatal("upstream absence was called an explicit empty value")
			}
		})
	}
}

func TestTimelineSessionContextPreservesProducerAndRejectsForeignIdentity(t *testing.T) {
	dir := withTraceDir(t)
	producer := sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir(), SessionID: "native"}
	pinned := producer
	pinned.Checkout = t.TempDir()
	activity := NewTraceActivity("codex", "PreToolUse").WithScope(producer)
	linked := activity.WithSessionContext(pinned)
	if linked.SessionRef != activity.SessionRef || linked.Correlation.SessionContextRef != "sref1_"+pinned.Key() {
		t.Fatal("continuity changed producer identity")
	}
	for _, field := range []string{"provider", "agent", "native"} {
		foreign := pinned
		switch field {
		case "provider":
			foreign.Provider = "muse"
		case "agent":
			foreign.AgentID = "other"
		case "native":
			foreign.SessionID = "other"
		}
		if activity.WithSessionContext(foreign).Correlation.SessionContextRef != "" {
			t.Fatalf("foreign %s joined", field)
		}
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil || len(rows) != 1 || rows[0].Stage != "activity.session" || rows[0].SessionRef != activity.SessionRef {
		t.Fatalf("continuity evidence: %+v %v", rows, err)
	}
}
