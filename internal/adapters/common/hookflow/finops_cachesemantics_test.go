package hookflow

import (
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The event lane takes cache accounting from whoever read the usage numbers,
// never a guess: an undeclared lane stays unpriced rather than mispriced.
func TestFinopsEventObservationTakesCacheAccountingFromTheUsage(t *testing.T) {
	input, output := 12, 4
	ev := client.DevEvent{EventType: client.EventTurnCompleted, EventID: "call", SessionID: "session", Model: "claude-opus-5-5", Tokens: &client.Tokens{Input: &input, Output: &output}}
	for _, declared := range []string{"subset", "separate", ""} {
		r := trace.Record{Provider: "muse", Lane: "otel", RequestID: "request", OccurredAt: time.Now().UTC(),
			Activity: &trace.ActivityEvidence{Usage: &trace.UsageEvidence{Scope: "call", CacheSemantics: declared}}}
		if got := finopsEventObservation(ev, r).CacheSemantics; got != declared {
			t.Errorf("declared %q, observation says %q", declared, got)
		}
	}
	// The observation's identity does not depend on its cache accounting.
	a := finopsEventObservation(ev, trace.Record{Provider: "muse", Lane: "otel", RequestID: "request", Activity: &trace.ActivityEvidence{Usage: &trace.UsageEvidence{CacheSemantics: "subset"}}})
	b := finopsEventObservation(ev, trace.Record{Provider: "muse", Lane: "otel", RequestID: "request", Activity: &trace.ActivityEvidence{Usage: &trace.UsageEvidence{}}})
	if a.ID != b.ID {
		t.Fatal("cache accounting moved the observation id")
	}
}

func TestMuseTelemetryCallCountsCachedInputOnce(t *testing.T) {
	s := finopsTestStore(t)
	defer s.Close()
	input, output, cached := 1000, 10, 800
	ev := client.DevEvent{EventType: client.EventTurnCompleted, EventID: "call", SessionID: "session", Model: "claude-opus-5-5", Tool: client.Tool{Name: "muse"},
		Tokens: &client.Tokens{Input: &input, Output: &output, CacheRead: &cached}, UsageCacheSemantics: "subset"}
	r := trace.Record{Provider: "muse", Lane: "otel", RequestID: "request", OccurredAt: time.Now().UTC(),
		Activity: &trace.ActivityEvidence{Usage: &trace.UsageEvidence{Scope: "call", CacheSemantics: "subset"}}}
	o := finopsEventObservation(ev, r)
	n, err := finops.Normalize(o)
	if err != nil {
		t.Fatal(err)
	}
	if n.Overlap != "" || n.Tokens.Total == nil || *n.Tokens.Total != int64(input+output) {
		t.Fatalf("Muse call counted as %+v (overlap %q)", n.Tokens, n.Overlap)
	}
}
