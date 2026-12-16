package claudecode

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFinopsTranscript(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assistantLine(id string, sidechain bool, oneHour int64) string {
	return fmt.Sprintf(`{"timestamp":"2026-11-16T10:00:00Z","isSidechain":%t,"message":{"id":%q,"model":"claude-opus-5-5","usage":{"input_tokens":2,"output_tokens":5,"cache_read_input_tokens":7,"cache_creation_input_tokens":300,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":%d}}}}`, sidechain, id, 300-oneHour, oneHour)
}

// Every call in a transcript is read back, past the collector's batch size,
// with the split the collector's own parser keeps.
func TestFinopsTranscriptCallsReadsTheWholeFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	var lines []string
	for i := range 40 {
		lines = append(lines, assistantLine(fmt.Sprintf("msg_%02d", i), false, int64(i)))
	}
	lines = append(lines, assistantLine("msg_child", true, 1), `not json`)
	writeFinopsTranscript(t, path, lines...)
	calls, err := ReadFinopsTranscriptCalls(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 40 {
		t.Fatalf("read %d calls, want 40", len(calls))
	}
	last := calls[39]
	if last.NativeID != "msg_39" || last.CacheWrite1h == nil || *last.CacheWrite1h != 39 || *last.Raw.CacheWrite != 300 || last.Model != "claude-opus-5-5" {
		t.Fatalf("last call %+v", last)
	}
	child, err := ReadFinopsTranscriptCalls(path, true)
	if err != nil || len(child) != 1 || child[0].NativeID != "msg_child" {
		t.Fatalf("sidechain calls %+v (%v)", child, err)
	}
	if _, err = ReadFinopsTranscriptCalls(filepath.Join(t.TempDir(), "absent.jsonl"), false); !os.IsNotExist(err) {
		t.Fatalf("absent transcript: %v", err)
	}
}

// Transcripts are found by session id in Claude Code's projects layout, whatever
// directory the session was started in; a subagent's calls come only from its
// own file, never from its parent's.
func TestFinopsTranscriptsFindsSessionAndSubagentFiles(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	session := "071e4d3d-80a4-4def-85f4-f460029325d8"
	other := "09f2ad60-666b-4a4a-8b3e-cf8770dff090"
	parent := filepath.Join(first, "projects", "-Users-dev-repo-sub", session+".jsonl")
	writeFinopsTranscript(t, parent, "{}")
	child := filepath.Join(first, "projects", "-Users-dev-repo-sub", session, "subagents", "agent-a420482ad7f42f7ae.jsonl")
	writeFinopsTranscript(t, child, "{}")
	elsewhere := filepath.Join(second, "projects", "-Users-dev-other", other+".jsonl")
	writeFinopsTranscript(t, elsewhere, "{}")
	if err := os.WriteFile(filepath.Join(second, "projects", "stray.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	transcripts := NewFinopsTranscripts(first, second, filepath.Join(t.TempDir(), "missing"))
	cases := []struct{ session, agent, want string }{
		{session, "", parent},
		{session, "a420482ad7f42f7ae", child},
		{session, "a000000000000000", filepath.Join(filepath.Dir(child), "agent-a000000000000000.jsonl")},
		{other, "", elsewhere},
		{"5a5a5a5a-0000-0000-0000-000000000000", "", ""},
		{"../" + session, "", ""},
		{session, "../../x", ""},
		{"", "", ""},
	}
	for _, c := range cases {
		if got := transcripts.Path(c.session, c.agent); got != c.want {
			t.Errorf("Path(%q, %q) = %q, want %q", c.session, c.agent, got, c.want)
		}
	}
}
