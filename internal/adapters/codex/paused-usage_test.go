package codex

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/capturepause"
)

func TestRolloutWindowSkipsPausedUsageAndReasoning(t *testing.T) {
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
	raw := []byte(`{"timestamp":"2026-11-27T00:00:00Z","payload":{"info":{"total_token_usage":{"output_tokens":1}}}}
{"timestamp":"2026-11-27T00:00:01Z","payload":{"info":{"total_token_usage":{"output_tokens":8}}}}
{"timestamp":"2026-11-27T00:00:01Z","payload":{"type":"reasoning","summary":[{"text":"paused reasoning"}]}}
{"timestamp":"2026-11-27T00:00:02Z","payload":{"info":{"total_token_usage":{"output_tokens":10}}}}
{"timestamp":"2026-11-27T00:00:02Z","payload":{"type":"reasoning","summary":[{"text":"resumed reasoning"}]}}
`)
	window, err := readRolloutWindow(bytes.NewReader(raw), int64(len(raw)), 0, capturepause.Read(home))
	if err != nil {
		t.Fatal(err)
	}
	if window.Output != 3 || !strings.Contains(window.Thinking, "resumed reasoning") || strings.Contains(window.Thinking, "paused reasoning") {
		t.Fatalf("window did not preserve only active activity: %+v", window)
	}
	rollout := filepath.Join(home, "rollout.jsonl")
	const onlyPaused = `{"timestamp":"2026-11-27T00:00:01Z","payload":{"info":{"total_token_usage":{"output_tokens":8}}}}`
	if err := os.WriteFile(rollout, []byte(onlyPaused+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if tokens, _, err := readRolloutUsage(rollout, capturepause.Read(home)); err != nil || tokens != nil {
		t.Fatalf("paused-only rollout reported usage: %+v, %v", tokens, err)
	}
}
