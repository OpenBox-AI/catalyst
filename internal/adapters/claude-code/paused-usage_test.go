package claudecode

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/capturepause"
)

func TestTranscriptSkipsPausedUsageAndReasoning(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "protection-lifecycle"), 0700); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 27, 0, 0, 1, 0, time.UTC)
	if err := capturepause.Start(home, "test", start); err != nil {
		t.Fatal(err)
	}
	if err := capturepause.Finish(home, "test", start.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"timestamp":"2026-11-27T00:00:00Z","message":{"usage":{"output_tokens":1}}}
{"timestamp":"2026-11-27T00:00:01Z","message":{"usage":{"output_tokens":7},"content":[{"type":"thinking","thinking":"paused reasoning"}]}}
{"timestamp":"2026-11-27T00:00:02Z","message":{"usage":{"output_tokens":2},"content":[{"type":"thinking","thinking":"resumed reasoning"}]}}
`)
	path := filepath.Join(home, "transcript.jsonl")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	pauses := capturepause.Read(home)
	window, next, err := readTurnUsage(path, hookflow.TurnPos{}, false, pauses)
	if err != nil || window.Output != 3 || window.Thinking != "resumed reasoning" || next.Offset != int64(len(raw)) {
		t.Fatalf("unexpected turn window %+v at %d: %v", window, next.Offset, err)
	}
	tokens, _, err := readTranscriptUsage(path, pauses)
	if err != nil || tokens == nil || tokens.Output == nil || *tokens.Output != 3 {
		t.Fatalf("unexpected whole-session usage %+v: %v", tokens, err)
	}
}
