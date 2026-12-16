package claudecode

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
)

// Claude Code's transcript reports how much of each cache write used the
// 1-hour cache; that split is what lets a cache write be priced.
func TestFinopsTranscriptKeepsTheCacheWriteDuration(t *testing.T) {
	line := func(id, creation string) string {
		return `{"timestamp":"2026-11-17T00:00:00Z","message":{"id":"` + id + `","model":"claude-opus-5-5","usage":{"input_tokens":2,"output_tokens":5,"cache_read_input_tokens":7,"cache_creation_input_tokens":300` + creation + `}}}` + "\n"
	}
	raw := []byte(line("split", `,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":200}`) +
		line("no_split", ``) +
		line("mismatch", `,"cache_creation":{"ephemeral_5m_input_tokens":1,"ephemeral_1h_input_tokens":2}`))
	units, _ := parseFinopsTranscript(false)(raw, hookflow.FinopsSourceCursor{})
	if len(units) != 3 {
		t.Fatalf("units %d", len(units))
	}
	want := map[string]int64{"split": 200, "no_split": -1, "mismatch": -1}
	for _, u := range units {
		got := int64(-1)
		if u.CacheWrite1h != nil {
			got = *u.CacheWrite1h
		}
		if got != want[u.NativeID] {
			t.Errorf("%s: one-hour writes %d, want %d", u.NativeID, got, want[u.NativeID])
		}
		if *u.Raw.CacheWrite != 300 || *u.Raw.Input != 2 {
			t.Errorf("%s: raw usage changed: %+v", u.NativeID, u.Raw)
		}
	}
}
