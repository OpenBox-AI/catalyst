package hookflow

import (
	"context"
	"os"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/launchcontext"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// TraceActivity is immutable invocation-local provenance. Pass a copy through
// hook arguments or context; it is never stored as a current action on Engine.
type TraceActivity struct {
	Checkout             string
	FinopsPromptEligible bool
	AgentID              string
	InvocationID         string
	Provider             string
	SessionID            string
	SessionRef           string
	RequestID            string
	Hook                 string
	Kind                 string
	Tool                 string
	Correlation          trace.Correlation
	EvaluatedSessionRef  string
	ContentPrivate       bool
	localShell           *trace.ContentField
	// holdRoute and alwaysAsk are labels of a held action's route. They are
	// set only while the table that routes holds is in use.
	holdRoute, holdOwner, alwaysAsk string
	// hold goes on the record of a refusal. A copy with other facts gets its
	// own value (withHold).
	hold *trace.HoldEvidence
}

func NewTraceActivity(provider, hook string) TraceActivity {
	kind := "observation"
	switch hook {
	case "UserPromptSubmit":
		kind = "prompt"
	case "PreToolUse", "PostToolUse", "PostToolUseFailure", "PermissionRequest":
		kind = "tool"
	case "PreLLMCall", "PostLLMCall":
		kind = "model"
	case "Stop", "SubagentStop":
		kind = "review"
	case "SessionStart", "SessionEnd", "SubagentStart", "PreCompact", "PostCompact":
		kind = "lifecycle"
	}
	return TraceActivity{InvocationID: uuid.NewString(), Provider: provider, Hook: hook, Kind: kind}
}

func (a TraceActivity) WithScope(scope sessionstate.Scope) TraceActivity {
	if scope.Validate() == nil && scope.Provider == a.Provider {
		a.Checkout = scope.Checkout
		a.AgentID = scope.AgentID
		a.SessionID = scope.SessionID
		a.SessionRef = "sref1_" + scope.Key()
	}
	return a
}

var activityLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

func structuralLabel(value string) string {
	if !activityLabel.MatchString(value) {
		return ""
	}
	return value
}

func correlationID(value string) string {
	if len(value) > 512 || strings.ContainsAny(value, "\x00\r\n") {
		return ""
	}
	return value
}

func (a TraceActivity) Record(r trace.Record) trace.Record {
	if a.InvocationID == "" {
		return r
	}
	if a.holdRoute != "" && r.Detail != nil && (r.Stage == trace.StageDecisionFinding || r.Stage == trace.StageDecisionRetry) {
		r.Detail["hold_route"], r.Detail["hold_owner"] = a.holdRoute, a.holdOwner
		if a.alwaysAsk != "" {
			r.Detail["always_ask"] = a.alwaysAsk
		}
	}
	r.Provider = a.Provider
	if a.SessionID != "" {
		r.SessionID = a.SessionID
	}
	r.SessionRef = a.SessionRef
	r.HookInvocationID = a.InvocationID
	if a.RequestID != "" {
		r.RequestID = correlationID(a.RequestID)
	}
	r.EventType = a.Hook
	c := a.Correlation
	c.ToolCallID = correlationID(c.ToolCallID)
	c.TurnID = correlationID(c.TurnID)
	c.ThreadID = correlationID(c.ThreadID)
	c.ParentID = correlationID(c.ParentID)
	c.WireActivityID = correlationID(c.WireActivityID)
	c.LaunchID = correlationID(c.LaunchID)
	r.Correlation = &c
	if r.Activity == nil {
		r.Activity = &trace.ActivityEvidence{Version: 1, Kind: a.Kind, Source: "hook", Tool: structuralLabel(a.Tool)}
	}
	setLabel(r.Activity, trace.LabelHook, structuralLabel(a.Hook))
	return r
}

// setLabel sets one structural label, skipping an empty value so a record
// never claims a fact nobody reported.
func setLabel(a *trace.ActivityEvidence, key, value string) {
	if a == nil || value == "" {
		return
	}
	if a.Labels == nil {
		a.Labels = map[string]string{}
	}
	a.Labels[key] = value
}

// LocalTextField is one piece of free text a hook payload carries for the
// developer's own timeline. Withheld marks text whose turn may not be kept,
// whatever content capture says.
type LocalTextField struct {
	Name, Value string
	Withheld    bool
}

// LocalText records free text that never egresses (a message the agent
// showed, a resumed session's title) on a local-only record of this
// invocation, as capture-gated content. Text is kept only for a scoped,
// non-private invocation with capture on, and is run through the adapter's
// redactor before the trace's own. Empty fields are not facts; with none
// left nothing is written.
func (a TraceActivity) LocalText(redact func(string) string, fields ...LocalTextField) {
	if a.InvocationID == "" {
		return
	}
	capture, err := devconfig.ResolveContentCaptureFor(a.Provider)
	capture = err == nil && capture
	scoped := a.Provider != "" && a.SessionRef != ""
	content := map[string]trace.ContentField{}
	for _, f := range fields {
		if f.Value == "" {
			continue
		}
		field := trace.ContentField{State: "not_recorded"}
		if scoped && !f.Withheld && !a.ContentPrivate {
			field = trace.CaptureField(RedactWith(redact, f.Value), true, capture)
		}
		content[f.Name] = field
	}
	if len(content) == 0 {
		return
	}
	r := a.Record(trace.Record{Stage: "activity.facts"})
	setLabel(r.Activity, trace.LabelPromptID, r.Correlation.TurnID)
	r.Activity.Content = map[string]trace.ContentAvailability{}
	for name, field := range content {
		r.Activity.Content[name] = field.Availability()
	}
	r.Detail = map[string]any{"content": content}
	trace.Emit(r)
}

func (a TraceActivity) Emit(r trace.Record) {
	if a.InvocationID != "" {
		trace.Emit(a.Record(r))
	}
}

// Governance records evaluation separately from the response actually emitted.
// Refused alone is intent: a failed provider write is not a prevented action.
func (a TraceActivity) Governance(dec decision.Decision, res ApplyResult) {
	// Evaluation has no presence bit, so an empty upstream string cannot
	// establish that the provider explicitly supplied an empty reason.
	if dec.Evaluation.Reason == "" {
		a.AppliedGovernance(string(dec.Evaluation.Verdict), dec.Source, res)
		return
	}
	reason := dec.Evaluation.Reason
	if res.Warned {
		reason = redact(reason)
	}
	a.AppliedGovernance(string(dec.Evaluation.Verdict), dec.Source, res, reason)
}

func (a TraceActivity) ForEvaluation(scope sessionstate.Scope) TraceActivity {
	if scope.Validate() == nil {
		a.EvaluatedSessionRef = "sref1_" + scope.Key()
	}
	return a
}

// evaluatedLocally records what the check decided before the provider's final
// response is written. A check with no explanation has no reason field value.
func (a TraceActivity) evaluatedLocally(verdict, source, reason string) {
	var reasons []string
	if reason != "" {
		reasons = []string{reason}
	}
	a.AppliedGovernance(verdict, source, ApplyResult{WriteState: "not_rendered"}, reasons...)
}

func (a TraceActivity) AppliedGovernance(verdict, source string, res ApplyResult, reason ...string) {
	if a.InvocationID == "" {
		return
	}
	applied := res.Decision
	if res.Warned {
		applied = "warn"
	}
	r := a.Record(trace.Record{Stage: "activity.governance"})
	r.Activity.Governance = &trace.GovernanceEvidence{
		Verdict: structuralLabel(verdict), Source: structuralLabel(source),
		Applied: structuralLabel(applied), Emitted: res.Emitted || res.BytesWritten > 0, Refused: res.Refused,
		WriteState: res.WriteState, BytesExpected: res.BytesExpected, BytesWritten: res.BytesWritten,
		EvaluatedSessionRef: a.EvaluatedSessionRef,
	}
	if verdict == "deny" && res.Refused {
		r.Activity.Hold = a.hold
	}
	// Omitted and safety-private reasons never acquire content or byte counts.
	field := trace.ContentField{State: "not_recorded"}
	if len(reason) > 0 && !a.ContentPrivate && a.SessionRef != "" {
		capture, err := devconfig.ResolveContentCaptureFor(a.Provider)
		field = trace.CaptureField(reason[0], true, err == nil && capture)
	}
	r.Activity.Content = map[string]trace.ContentAvailability{"reason": field.Availability()}
	r.Detail = map[string]any{"content": map[string]trace.ContentField{"reason": field}}
	if verdict != "consumed" && res.Refused && res.Emitted && res.WriteState == "complete" && (res.Decision == "deny" || res.Decision == "block" || res.Decision == "halt") {
		r.Activity.Execution = "prevented"
	}
	trace.Emit(r)
}

// Mapped attaches the existing mapper's event alias without changing that event
// or invoking the mapper again. Its already-filtered content remains private.
func (a TraceActivity) Mapped(ev client.DevEvent) client.DevEvent {
	if a.InvocationID == "" {
		return ev
	}
	capture, err := devconfig.ResolveContentCaptureFor(a.Provider)
	capture = err == nil && capture
	r := EventActivity(WithTraceActivity(context.Background(), a), ev, "hook", capture)
	r.Stage = "activity.mapped"
	CollectFinopsEvent(WithTraceActivity(context.Background(), a), ev, r, a.Checkout)
	trace.Emit(r)
	return BindEventProvenance(ev, r)
}

// Local records native observations without cloud eligibility, spooling, or
// delivery. Only native invocation/call identities can join these records.
func (a TraceActivity) Local(ev client.DevEvent, allowContent bool) {
	if a.InvocationID == "" {
		return
	}
	withheld := !allowContent || a.ContentPrivate
	if withheld {
		ev.Content = nil
		if ev.Span != nil {
			span := *ev.Span
			span.RequestBody, span.ResponseBody = "", ""
			ev.Span = &span
		}
	}
	capture, err := devconfig.ResolveContentCaptureFor(a.Provider)
	r := EventActivity(WithTraceActivity(context.Background(), a), ev, "hook", err == nil && capture)
	if withheld && r.Activity.Kind == "model" {
		state := "not_recorded"
		if err == nil && !capture {
			state = "capture_disabled"
		}
		content := map[string]trace.ContentField{}
		for _, name := range []string{"input", "output"} {
			field := trace.ContentField{State: state}
			content[name], r.Activity.Content[name] = field, field.Availability()
		}
		r.Detail = map[string]any{"content": content}
	}
	CollectFinopsEvent(WithTraceActivity(context.Background(), a), ev, r, a.Checkout)
	r.Stage = "activity.local"
	r.EventID, r.ActivityID = "", ""
	r.Correlation.WireActivityID = ""
	trace.Emit(r)
}

// WithSessionContextFor links trace continuity even when goal checks are disabled.
// Resolving the context does not enable evaluation or change enforcement.
func (a TraceActivity) WithSessionContextFor(projectDir string) TraceActivity {
	scope, err := GoalScopeFor(a.Provider, a.SessionID, projectDir)
	if err != nil {
		return a
	}
	return a.WithSessionContext(scope)
}

// WithSessionContext records the pinned session separately from the producer
// checkout, including calls that safety refuses before local evaluation.
func (a TraceActivity) WithSessionContext(scope sessionstate.Scope) TraceActivity {
	if a.SessionRef == "" || scope.Validate() != nil || scope.Provider != a.Provider || scope.SessionID != a.SessionID || scope.AgentID != a.AgentID {
		return a
	}
	a.Correlation.SessionContextRef = "sref1_" + scope.Key()
	a.Emit(trace.Record{Stage: "activity.session", Outcome: "linked"})
	return a
}

type traceActivityKey struct{}

func WithTraceActivity(ctx context.Context, a TraceActivity) context.Context {
	return context.WithValue(ctx, traceActivityKey{}, a)
}

func TraceActivityFrom(ctx context.Context) TraceActivity {
	if ctx == nil {
		return TraceActivity{}
	}
	if a, ok := ctx.Value(traceActivityKey{}).(TraceActivity); ok {
		return a
	}
	return TraceActivity{}
}

// ObserveScope links initial input diagnostics to the complete producer scope.
// Launch bindings take precedence over goal continuity pins; their authority
// remains immutable when a tool later runs from another directory.
func (a TraceActivity) ObserveScope(native, projectDir, tool string, correlation trace.Correlation) TraceActivity {
	a.SessionID = correlationID(native)
	a.Tool = tool
	a.Correlation = correlation
	scope, err := SourceScopeFor(a.Provider, native, projectDir)
	token := os.Getenv(launchcontext.Env)
	if a.Provider == "codex" && token != "" {
		store, storeErr := launchcontext.DefaultStore()
		if storeErr != nil {
			return a
		}
		producer, resolveErr := store.Resolve(token)
		if resolveErr != nil {
			return a
		}
		a.Correlation.LaunchID = producer.ID
		if producer.Reference(native) != "" {
			agent := devconfig.ResolveAgentID()
			if agent == "" {
				agent = sessionstate.UnregisteredAgent
			}
			scope = sessionstate.Scope{Provider: a.Provider, AgentID: agent, Checkout: producer.Checkout, SessionID: native}
			err = scope.Validate()
		}
		if err != nil {
			return a
		}
		producer, err = store.Bind(token, scope)
		if err != nil {
			a.Emit(trace.Record{Stage: "activity.scope", Outcome: "conflict"})
			return a
		}
		if producer.Reference(native) == "" {
			return a
		}
	}
	if err == nil {
		a = a.WithScope(scope)
		a.Emit(trace.Record{Stage: "activity.scope", Outcome: "linked"})
	}
	return a
}
