package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/telemetryemit"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/launchcontext"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineCodexCompletionObservationsAreNotDistinctCalls(t *testing.T) {
	isolateHomeOnly(t)
	dir := t.TempDir()
	restore := trace.SetDefault(&trace.Writer{Dir: dir})
	defer restore()
	remote := 0
	deliver := deliverLocalOrRemote("otel", trace.StageTelemetry, func(context.Context, client.DevEvent) bool { remote++; return true })
	em := &telemetryemit.Emitter{Mapper: telemetryemit.New("did:aip:fixture", telemetryemit.Policy{Elected: func() bool { return true }}).WithToolName("codex").WithSessionAttr("conversation.id").WithFieldMap(telemetryemit.CodexFieldMap), Deliver: deliver}
	ctx := launchcontext.WithContext(context.Background(), launchcontext.Context{ID: "launch", Provider: "codex", Bindings: map[string]string{"native": "sref1_reference"}})
	at := time.Date(2026, 11, 14, 1, 0, 0, 0, time.UTC)
	for i, facts := range []map[string]string{{"duration_ms": "12"}, {"input_token_count": "1", "output_token_count": "2"}} {
		attrs := map[string]string{"conversation.id": "native", "event.name": "codex.sse_event", "event.kind": "response.completed", "model": "fixture"}
		for k, v := range facts {
			attrs[k] = v
		}
		if err := em.Emit(ctx, telemetry.Record{Signal: telemetry.SignalLogs, EventName: "codex.sse_event", Timestamp: at.Add(time.Duration(i) * time.Millisecond), Attrs: attrs}); err != nil {
			t.Fatal(err)
		}
	}
	rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == "activity.observed" })
	if err != nil || remote != 4 || len(rows) != 4 {
		t.Fatalf("remote=%d local=%d err=%v", remote, len(rows), err)
	}
	observations := map[string]int{}
	for _, r := range rows {
		observations[r.RequestID]++
		if r.Correlation.RequestIdentity != "synthetic_observation" || r.SessionRef != "sref1_reference" || r.Activity.Execution != "unreported" {
			t.Fatal("observation claimed native call identity or execution")
		}
		if r.Activity.Usage != nil && r.Activity.Usage.Scope != "observation" {
			t.Fatal("ambiguous usage claimed unique call scope")
		}
		if r.Activity.Usage != nil && r.Activity.Timing != nil {
			t.Fatal("unrelated completion observations merged")
		}
	}
	if len(observations) != 2 {
		t.Fatalf("expected 2 observations, got %d", len(observations))
	}
	for _, n := range observations {
		if n != 2 {
			t.Fatal("mapped pair lost its source observation")
		}
	}
	if rows[1].Activity.Timing == nil || rows[1].Activity.Timing.Value != 12 || rows[1].OccurredAt != at {
		t.Fatal("source occurrence time or reported duration lost")
	}
}

func TestTimelineLanePreservesLocalEvidenceAndRemoteEvent(t *testing.T) {
	isolateHomeOnly(t)
	dir := t.TempDir()
	restore := trace.SetDefault(&trace.Writer{Dir: dir})
	defer restore()
	n := 11
	ev := client.DevEvent{EventID: "event", SessionID: "native", EventType: client.EventTurnCompleted, Tool: client.Tool{Name: "codex"}, Model: "gpt-test", OtelRequestID: "call", Tokens: &client.Tokens{Output: &n}}
	expected, _ := json.Marshal(ev)
	calls := 0
	deliver := deliverLocalOrRemote("otel", trace.StageTelemetry, func(_ context.Context, got client.DevEvent) bool {
		calls++
		b, _ := json.Marshal(got)
		if string(b) != string(expected) {
			t.Fatal("remote contract changed")
		}
		return true
	})
	ctx := launchcontext.WithContext(context.Background(), launchcontext.Context{ID: "launch", Provider: "codex", Bindings: map[string]string{"native": "sref1_reference"}})
	if !deliver(ctx, ev) || calls != 1 {
		t.Fatal("delivery semantics changed")
	}
	rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == "activity.observed" })
	if err != nil || len(rows) != 1 {
		t.Fatalf("missing local model evidence: rows=%d err=%v", len(rows), err)
	}
	r := rows[0]
	if r.SessionRef != "sref1_reference" || r.Activity.Model != "gpt-test" || r.Activity.Usage.Output == nil || *r.Activity.Usage.Output != 11 {
		t.Fatal("lost scoped model facts")
	}
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), "succeeded") {
		t.Fatal("queue acceptance claimed execution success")
	}
}

func TestTimelineLaneDeliveryOutcomes(t *testing.T) {
	for _, provider := range []string{"claude-code", "codex", "muse"} {
		for _, status := range []string{"recorded_local", "queued", "queue_refused"} {
			t.Run(provider+"/"+status, func(t *testing.T) {
				isolateHomeOnly(t)
				if status == "recorded_local" {
					t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
				}
				dir := t.TempDir()
				t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
				scope := sessionstate.Scope{Provider: provider, AgentID: "agent", Checkout: t.TempDir(), SessionID: "native"}
				action := hookflow.NewTraceActivity(provider, "Stop").WithScope(scope)
				ctx := hookflow.WithTraceActivity(context.Background(), action)
				n := 4
				ev := client.DevEvent{EventID: "event", SessionID: scope.SessionID, EventType: client.EventTurnCompleted, Tool: client.Tool{Name: provider}, OtelRequestID: "request", Tokens: &client.Tokens{Output: &n}}
				original, _ := json.Marshal(ev)
				calls := 0
				deliver := deliverLocalOrRemote("otel", trace.StageTelemetry, func(_ context.Context, got client.DevEvent) bool {
					calls++
					raw, _ := json.Marshal(got)
					if string(raw) != string(original) {
						t.Fatal("remote payload changed")
					}
					return status == "queued"
				})
				if deliver(ctx, ev) != (status != "queue_refused") {
					t.Fatal("delivery result changed")
				}
				if (calls == 0) != (status == "recorded_local") || calls > 1 {
					t.Fatalf("remote calls=%d", calls)
				}
				rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Activity != nil })
				if err != nil || len(rows) != 2 {
					t.Fatalf("records=%d err=%v", len(rows), err)
				}
				observation, delivery := rows[0], rows[1]
				if observation.Stage != "activity.observed" || delivery.Stage != "activity.delivery" || delivery.Activity.Delivery != status {
					t.Fatal("missing ordered delivery evidence")
				}
				if delivery.EventID != observation.EventID || delivery.RequestID != observation.RequestID || delivery.SessionRef != action.SessionRef || delivery.HookInvocationID != action.InvocationID {
					t.Fatal("delivery lost exact event identity")
				}
				if delivery.Activity.Usage != nil || delivery.Detail != nil || delivery.Activity.Content != nil || delivery.Activity.Execution != "" {
					t.Fatal("delivery duplicated model facts")
				}
			})
		}
	}
}
