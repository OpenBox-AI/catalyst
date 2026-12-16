package hookflow

import (
	"encoding/hex"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func eventActivityKind(eventType client.EventType) string {
	switch eventType {
	case client.EventPromptSubmitted:
		return "prompt"
	case client.EventToolCall, client.EventToolResult:
		return "tool"
	case client.EventSessionStarted, client.EventSessionEnded, client.EventSubagentStarted:
		return "lifecycle"
	case client.EventTurnStarted, client.EventTurnCompleted, client.EventModelCallRequested, client.EventModelCallFinished:
		return "model"
	default:
		return "observation"
	}
}

// MappedStructural binds the actual evaluation event without reading its
// enforcement-only content. That event can differ from the observe copy.
func (a TraceActivity) MappedStructural(ev client.DevEvent) client.DevEvent {
	if a.InvocationID == "" || a.SessionID != ev.SessionID {
		return ev
	}
	r := a.Record(trace.Record{Stage: "activity.mapped"})
	r.EventID, r.ActivityID, r.RunID = ev.EventID, client.WireActivityID(ev), ev.RunID
	r.EventType, r.Lane = string(ev.EventType), laneOf(ev)
	r.Correlation.WireActivityID = r.ActivityID
	r.Activity.Kind = eventActivityKind(ev.EventType)
	copyEventLabels(r.Activity, ev)
	ev = BindEventProvenance(ev, r)
	if ev.LocalProvenance != nil {
		trace.Emit(r)
	}
	return ev
}

// BindEventProvenance freezes the identity already established by the producer.
// Only structural fields travel with queued events; content remains in trace.
func BindEventProvenance(ev client.DevEvent, r trace.Record) client.DevEvent {
	ev.LocalProvenance = nil
	if r.Activity == nil || r.Activity.Version != 1 || r.EventID != ev.EventID || r.ActivityID != client.WireActivityID(ev) || r.SessionID != ev.SessionID {
		return ev
	}
	p := &client.EventProvenance{
		Version: 1, Provider: r.Provider, SessionID: r.SessionID, SessionRef: r.SessionRef,
		HookInvocationID: r.HookInvocationID, EventID: r.EventID, WireActivityID: r.ActivityID,
		Kind: r.Activity.Kind, Source: r.Activity.Source, Tool: r.Activity.Tool, RequestID: r.RequestID,
	}
	if c := r.Correlation; c != nil {
		p.ToolCallID, p.TurnID, p.ThreadID, p.ParentID = c.ToolCallID, c.TurnID, c.ThreadID, c.ParentID
		p.LaunchID, p.RequestIdentity = c.LaunchID, c.RequestIdentity
	}
	ev.LocalProvenance = p
	if !validEventProvenance(ev) {
		ev.LocalProvenance = nil
	}
	return ev
}

func validEventProvenance(ev client.DevEvent) bool {
	p := ev.LocalProvenance
	if p == nil || p.Version != 1 || p.SessionID == "" || p.SessionID != ev.SessionID || p.EventID == "" || p.EventID != ev.EventID || p.WireActivityID != client.WireActivityID(ev) {
		return false
	}
	switch p.Provider {
	case "claude-code", "codex", "muse":
	default:
		return false
	}
	if provider := providerOf(ev); provider != "" && provider != p.Provider {
		return false
	}
	if !strings.HasPrefix(p.SessionRef, "sref1_") || len(p.SessionRef) != 70 {
		return false
	}
	if _, err := hex.DecodeString(p.SessionRef[6:]); err != nil {
		return false
	}
	switch p.Kind {
	case "prompt", "tool", "model", "lifecycle", "review", "observation", "goal":
	default:
		return false
	}
	if p.Source != "hook" && p.Source != "model" {
		return false
	}
	if p.Tool != structuralLabel(p.Tool) || (p.RequestIdentity != "" && p.RequestIdentity != "synthetic_observation") {
		return false
	}
	for _, id := range []string{p.SessionID, p.EventID, p.WireActivityID, p.HookInvocationID, p.RequestID, p.ToolCallID, p.TurnID, p.ThreadID, p.ParentID, p.LaunchID} {
		if id != correlationID(id) {
			return false
		}
	}
	return true
}

func applyEventProvenance(r trace.Record, ev client.DevEvent) trace.Record {
	if !validEventProvenance(ev) {
		return r
	}
	p := ev.LocalProvenance
	r.Provider, r.SessionRef, r.HookInvocationID = p.Provider, p.SessionRef, p.HookInvocationID
	r.RequestID = p.RequestID
	r.Correlation = &trace.Correlation{WireActivityID: p.WireActivityID, ToolCallID: p.ToolCallID, TurnID: p.TurnID, ThreadID: p.ThreadID, ParentID: p.ParentID, LaunchID: p.LaunchID, RequestIdentity: p.RequestIdentity}
	r.Activity = &trace.ActivityEvidence{Version: 1, Kind: p.Kind, Source: p.Source, Tool: p.Tool}
	return r
}
