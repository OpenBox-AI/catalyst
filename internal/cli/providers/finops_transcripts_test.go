package providers

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFinopsTranscriptsAreReachedThroughTheRegistry(t *testing.T) {
	config := t.TempDir()
	dir := filepath.Join(config, "projects", "-Users-dev-repo")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"timestamp":"2026-11-16T10:00:00Z","message":{"id":"msg-1","model":"claude-opus-5-5","usage":{"input_tokens":2,"output_tokens":5,"cache_read_input_tokens":7,"cache_creation_input_tokens":300,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":200}}}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "session-1.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	transcripts := NewFinopsTranscripts("claude-code", config)
	if transcripts == nil {
		t.Fatal("Claude Code has no transcript reader")
	}
	path := transcripts.Path("session-1", "")
	if path != filepath.Join(dir, "session-1.jsonl") {
		t.Fatalf("path %q", path)
	}
	calls, err := transcripts.ReadCalls(path, false)
	if err != nil || len(calls) != 1 || calls[0].CacheWrite1h == nil || *calls[0].CacheWrite1h != 200 {
		t.Fatalf("calls %+v %v", calls, err)
	}
	for _, name := range []string{"codex", "muse", "unknown"} {
		if NewFinopsTranscripts(name, config) != nil {
			t.Errorf("%s has a transcript reader", name)
		}
	}
}
