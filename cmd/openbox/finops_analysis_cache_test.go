package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// OpenBox's own classification calls are priced like any other: the usage
// reader declares how the numbers count cache tokens from the usage itself,
// whichever tool ran the call, and keeps Claude's cache-duration split.
func TestFinopsAnalysisUsageDeclaresItsCacheAccounting(t *testing.T) {
	job := finops.Job{ID: "job", Epoch: 2, Project: "project", SessionID: "session"}
	cases := []struct {
		provider, usage, semantics string
		oneHour                    int64 // -1: no split
	}{
		{"some-future-agent", `{"input_tokens":3,"output_tokens":5,"cache_read_input_tokens":40,"cache_creation_input_tokens":30,"cache_creation":{"ephemeral_5m_input_tokens":10,"ephemeral_1h_input_tokens":20}}`, "separate", 20},
		{"claude-code", `{"input_tokens":3,"output_tokens":5,"cache_creation_input_tokens":30}`, "separate", -1},
		{"muse", `{"input_tokens":100,"cached_input_tokens":60,"output_tokens":10}`, "subset", -1},
		{"codex", `{"input_tokens":100,"output_tokens":10}`, "", -1},
	}
	for _, c := range cases {
		ev := lms.InvocationEvent{Phase: "finish", Provider: c.provider, AttemptID: "attempt", RequestID: "request", At: time.Now(), UsageKnown: true,
			Invocation: lms.Invocation{Served: "claude-opus-5-5", Usage: json.RawMessage(c.usage)}}
		o := finopsAttempt(job, ev)
		if o.CacheSemantics != c.semantics {
			t.Errorf("%s: cache accounting %q, want %q", c.provider, o.CacheSemantics, c.semantics)
		}
		got := int64(-1)
		if o.CacheWrite1h != nil {
			got = *o.CacheWrite1h
		}
		if got != c.oneHour {
			t.Errorf("%s: one-hour writes %d, want %d", c.provider, got, c.oneHour)
		}
	}
}
