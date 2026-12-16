package hookflow

import (
	"context"
	"encoding/hex"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/launchcontext"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// EventActivity is an allowlisted local projection, independent of remote
// serialization. Caller-supplied capture applies to this provider only.
func EventActivity(ctx context.Context, ev client.DevEvent, lane string, capture bool) trace.Record {
	provider := providerOf(ev)
	a := TraceActivityFrom(ctx)
	// Tool events name the invoked tool, not its provider. Explicit hook
	// provenance supplies that provider without modifying remote metadata.
	if provider == "" && a.InvocationID != "" && a.SessionID == ev.SessionID {
		provider = a.Provider
	}
	if provider == "" {
		provider = ev.Tool.Name
	}
	switch provider {
	case "codex", "claude-code", "muse":
	default:
		provider = ""
	}
	kind, source, execution := eventActivityKind(ev.EventType), "hook", "unreported"
	if ev.EventType == client.EventToolCall {
		execution = "not_observed"
	} else if ev.EventType == client.EventToolResult {
		execution = "result_received"
	}
	if lane != "hook" {
		source = "model"
	}
	if ev.Status == client.StatusFailed {
		execution = "failed"
	} else if ev.Status == client.StatusCompleted && provider != "codex" {
		execution = "succeeded"
	}
	occurred, _ := time.Parse(time.RFC3339Nano, ev.Timestamp)
	r := trace.ActivityRecord(kind, source, occurred)
	r.Provider = provider
	r.SessionID = correlationID(ev.SessionID)
	r.EventID = correlationID(ev.EventID)
	r.RunID = correlationID(ev.RunID)
	switch lane {
	case "otel":
		r.RequestID = correlationID(ev.OtelRequestID)
	case "proxy":
		r.RequestID = correlationID(ev.ProxyRequestID)
	case "gateway":
		r.RequestID = correlationID(ev.GatewayRequestID)
	}
	r.EventType = string(ev.EventType)
	r.Lane = lane
	r.ActivityID = correlationID(client.WireActivityID(ev))
	r.Correlation = &trace.Correlation{WireActivityID: r.ActivityID}
	if origin, ok := trace.OriginFrom(ctx); ok && origin.Provider == provider {
		r.Correlation.ThreadID = correlationID(origin.ThreadID)
		r.Correlation.ParentID = correlationID(origin.ParentID)
		if provider == "codex" && lane == "otel" {
			r.OccurredAt = origin.ObservedAt
			if ev.EventType == client.EventTurnCompleted {
				r.Activity.Timing = origin.Timing
			}
		}
	}
	if a.InvocationID != "" && a.Provider == provider && a.SessionID == ev.SessionID {
		r = a.Record(r)
		r.EventType = string(ev.EventType)
		r.Correlation.WireActivityID = r.ActivityID
		r.Activity.Tool = structuralLabel(a.Tool)
	}
	if c, ok := launchcontext.FromContext(ctx); ok && c.Provider == provider {
		r.SessionRef = c.Reference(ev.SessionID)
		r.Correlation.LaunchID = c.ID
		if r.Correlation.ThreadID == "" {
			r.Correlation.ThreadID = correlationID(ev.SessionID)
		}
	}
	// A lane knows only the tool's own session id; the session it belongs to
	// is the one that tool's hooks pinned for that id, never a guess.
	if r.SessionRef == "" && lane != "hook" && provider != "" {
		r.SessionRef = PinnedSessionRef(provider, ev.SessionID)
	}
	r.Activity.Model = structuralLabel(ev.Model)
	r.Activity.Execution = execution
	if lane != "hook" && !(provider == "codex" && lane == "otel") {
		start, startErr := time.Parse(time.RFC3339Nano, ev.StartedAt)
		end, endErr := time.Parse(time.RFC3339Nano, ev.EndedAt)
		if startErr == nil && endErr == nil && end.After(start) {
			r.Activity.Timing = &trace.TimingEvidence{Scope: "call", Unit: "ms", Value: float64(end.Sub(start)) / float64(time.Millisecond)}
		}
	}
	scope := "turn"
	if ev.SessionRollup {
		scope = "session"
	} else if ev.OtelRequestID != "" || ev.ProxyRequestID != "" || ev.GatewayRequestID != "" {
		scope = "call"
	}
	if provider == "codex" && lane == "otel" && ev.OtelRequestID != "" {
		// The exporter supplies observations, not native request identities.
		// Its generated pair is one observation; distinct pairs may describe
		// the same call, so neither call counts nor usage totals are provable.
		r.Correlation.RequestIdentity = "synthetic_observation"
		r.Activity.Execution = "unreported"
		scope = "observation"
	}
	if t := ev.Tokens; t != nil {
		r.Activity.Usage = &trace.UsageEvidence{Scope: scope, Input: t.Input, Output: t.Output, Total: t.Total, CacheRead: t.CacheRead, CacheCreation: t.CacheCreationInput, CacheSemantics: ev.UsageCacheSemantics}
	}
	r.Activity.Content = map[string]trace.ContentAvailability{}
	content := map[string]trace.ContentField{}
	scoped := provider != "" && r.SessionRef != ""
	put := func(name, value string, present bool) {
		field := trace.CaptureField(value, present, capture && scoped)
		if present && !scoped {
			field = trace.ContentField{State: "not_recorded"}
		}
		content[name] = field
		r.Activity.Content[name] = field.Availability()
	}
	if c := ev.Content; c != nil {
		switch kind {
		case "prompt":
			put("prompt", c.Prompt, true)
		case "tool":
			put("input", c.ToolInput, c.ToolInput != "")
			put("output", c.ToolOutput, ev.EventType == client.EventToolResult)
		default:
			put("output", c.Output, c.Output != "")
		}
		put("reason", c.SignalDetail, c.SignalDetail != "")
	} else {
		var names []string
		switch kind {
		case "prompt":
			names = []string{"prompt"}
		case "tool":
			names = []string{"input", "output"}
		}
		for _, name := range names {
			state := "not_recorded"
			if !capture && provider != "" {
				state = "capture_disabled"
			}
			field := trace.ContentField{State: state}
			content[name], r.Activity.Content[name] = field, field.Availability()
		}
	}
	// Reviewed local evidence takes precedence. When a mapper already
	// supplied an eligible redacted input, a missing review record alone
	// must not replace it with an unavailable marker.
	if lane == "hook" && ev.EventType == client.EventToolCall && r.HookInvocationID != "" &&
		a.Hook == "PreToolUse" && check.KindOf(a.Tool) == check.KindShell &&
		(a.localShell != nil || content["input"].State != "captured") {
		field := a.shellField(capture && scoped)
		content["input"], r.Activity.Content["input"] = field, field.Availability()
	}
	if kind == "model" {
		input, output := "", ""
		if ev.Span != nil {
			input, output = ev.Span.RequestBody, ev.Span.ResponseBody
		} else if ev.Content != nil {
			output = ev.Content.Output
		}
		put("input", input, input != "")
		put("output", output, output != "")
		if ev.Content == nil && ev.Span == nil {
			state := "not_recorded"
			if !capture && provider != "" {
				state = "capture_disabled"
			}
			for _, name := range []string{"input", "output"} {
				field := trace.ContentField{State: state}
				content[name], r.Activity.Content[name] = field, field.Availability()
			}
		}
		// Codex's current journal enrichment matches time/tokens, not a native
		// request identity. It cannot assert content for this exact model call.
		if provider == "codex" && ev.OtelRequestID != "" {
			for _, name := range []string{"input", "output"} {
				state := "not_recorded"
				if !capture {
					state = "capture_disabled"
				}
				field := trace.ContentField{State: state}
				content[name] = field
				r.Activity.Content[name] = field.Availability()
			}
		}
	}
	r.Detail = map[string]any{"content": content}
	if ev.EventType == client.EventCommitCreated {
		// Commit hashes are structural evidence. Never copy arbitrary metadata,
		// commit messages, branch names or remotes into the local activity log.
		commit := map[string]any{}
		for _, key := range []string{"commit_sha", "tree_sha"} {
			value, ok := ev.Metadata[key].(string)
			if !ok || (len(value) != 40 && len(value) != 64) {
				continue
			}
			if _, err := hex.DecodeString(value); err == nil {
				commit[key] = value
			}
		}
		r.Detail["commit"] = commit
	}
	if lane == "hook" {
		copyEventLabels(r.Activity, ev)
	}
	return r
}

// hookLabelKeys maps, per event type, the mapper's already-allowlisted
// metadata keys to the timeline's label names. The values are the ones core
// is sent: enum-checked or capped by the mapper, never free text.
var hookLabelKeys = map[client.EventType]map[string]string{
	client.EventSessionStarted:      {"source": trace.LabelSessionSource},
	client.EventPreCompact:          {"trigger": trace.LabelTrigger},
	client.EventConfigChange:        {"file_path": trace.LabelSettingsFile, "source": trace.LabelConfigSource},
	client.EventInstructionsLoaded:  {"file_path": trace.LabelSettingsFile, "memory_type": trace.LabelMemoryType, "load_reason": trace.LabelLoadReason},
	client.EventUserPromptExpansion: {"command_name": trace.LabelCommandName},
}

func copyEventLabels(a *trace.ActivityEvidence, ev client.DevEvent) {
	keys := map[string]string{"prompt_id": trace.LabelPromptID}
	for k, v := range hookLabelKeys[ev.EventType] {
		keys[k] = v
	}
	for key, label := range keys {
		value, _ := ev.Metadata[key].(string)
		value = correlationID(value)
		if label == trace.LabelCommandName {
			value = strings.TrimPrefix(value, "/")
		}
		setLabel(a, label, value)
	}
}
