package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func callOutput(id, text string) string {
	raw, _ := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{
		"type": "function_call_output", "call_id": id, "output": text}})
	return string(raw)
}

func TestFailedCalls(t *testing.T) {
	stdin := `{"type":"response_item","payload":{"type":"function_call","name":"write_stdin","call_id":"poll","arguments":"{\"session_id\":7,\"chars\":\"\"}"}}`
	for name, tc := range map[string]struct {
		lines []string
		want  []string
	}{
		"success":            {[]string{callOutput("a", "Wall time: 1 seconds\nProcess exited with code 0\nOutput:\nok")}, nil},
		"failure":            {[]string{callOutput("a", "Chunk ID: 1\nWall time: 1 seconds\nProcess exited with code 1\nOriginal token count: 3\nOutput:\nFAIL")}, []string{"a"}},
		"freeform":           {[]string{callOutput("a", "Exit code: 2\nWall time: 1 seconds\nOutput:\nx")}, []string{"a"}},
		"older object":       {[]string{callOutput("a", `{"output":"x","metadata":{"exit_code":3}}`)}, []string{"a"}},
		"look-alike output":  {[]string{callOutput("a", "Process exited with code 0\nOutput:\nProcess exited with code 1")}, nil},
		"output, no header":  {[]string{callOutput("a", "Exit code: 1\nsomething")}, nil},
		"background failure": {[]string{callOutput("run", "Process running with session ID 7\nOutput:\n"), stdin, callOutput("poll", "Process exited with code 1\nOutput:\n")}, []string{"poll", "run"}},
		"background, running": {[]string{callOutput("run", "Process running with session ID 7\nOutput:\n"), stdin,
			callOutput("poll", "Process running with session ID 7\nOutput:\n")}, nil},
		"damaged line": {[]string{`{"call_id"`, callOutput("a", "Exit code: 1\nOutput:\n")}, []string{"a"}},
		"past the part that is read": {[]string{callOutput("old", "Exit code: 1\nOutput:\n"), strings.Repeat("x", maxFailedCallsBytes),
			callOutput("new", "Exit code: 1\nOutput:\n")}, []string{"new"}},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rollout.jsonl")
			if err := os.WriteFile(path, []byte(strings.Join(tc.lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := failedCalls(path); !slices.Equal(got, tc.want) {
				t.Errorf("failedCalls = %q, want %q", got, tc.want)
			}
		})
	}
	if got := failedCalls(t.TempDir()); got != nil {
		t.Errorf("a directory gave %q", got)
	}
}
