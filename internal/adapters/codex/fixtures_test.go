package codex

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestFixtures_AllFiveEventsObserveOnly drives every testdata fixture (the
// v0.145.0-shaped payloads a manual validation pipes into the real
// binary) through the engine and asserts the observe contract for each:
// SessionStart/PostToolUse/SessionEnd write nothing, and every fixture spools
// with tool content under the default content-ON posture. UserPromptSubmit/PreToolUse are gated
// unconditionally now (ResolveEnforce always reports true); with no reachable
// control plane they deny (delivery is always fail-closed), but the
// escalation was never attempted (no client configured), so the gate's own
// SpoolObserve still appends each one's observe copy to the local spool as
// its first delivery attempt, same as before.
func TestFixtures_AllFiveEventsObserveOnly(t *testing.T) {
	spool := setHookEnv(t)
	storageCleanupOff(t)
	gated := map[string]bool{"UserPromptSubmit": true, "PreToolUse": true}
	fixtures := []struct{ sub, file string }{
		{"SessionStart", "sessionstart.json"},
		{"UserPromptSubmit", "userpromptsubmit.json"},
		{"PreToolUse", "pretooluse.json"},
		{"PostToolUse", "posttooluse-string.json"},
		{"SessionEnd", "sessionend.json"},
	}
	checkout := strconv.Quote(t.TempDir())
	for _, f := range fixtures {
		raw, err := os.ReadFile(filepath.Join("testdata", f.file))
		if err != nil {
			t.Fatalf("fixture %s: %v", f.file, err)
		}
		stdout, stderr := runHook(t, f.sub, strings.ReplaceAll(string(raw), `"/work/repo"`, checkout))
		switch {
		case gated[f.sub]:
			if !strings.Contains(stdout, `"permissionDecision":"deny"`) && !strings.Contains(stdout, `"decision":"block"`) {
				t.Fatalf("%s: gated with no reachable control plane must deny, got %q", f.sub, stdout)
			}
		case stdout != "":
			t.Fatalf("%s: stdout must be empty, got %q", f.sub, stdout)
		}
		if strings.Contains(stderr, "dropping") {
			t.Fatalf("%s: fixture failed to parse/map: %s", f.sub, stderr)
		}
	}

	entries, _ := os.ReadDir(spool)
	var lines int
	var spooled string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		raw, _ := os.ReadFile(filepath.Join(spool, e.Name()))
		lines += strings.Count(string(raw), "\n")
		spooled += string(raw)
	}
	if lines != 5 {
		t.Errorf("spooled %d events, want 5 (SessionStarted, PromptSubmitted, ToolCall, ToolResult, SessionEnded)", lines)
	}
	if !strings.Contains(spooled, "add a health endpoint") {
		t.Errorf("default content-ON posture should capture the prompt; spool: %s", spooled)
	}
	for _, want := range []string{"go test ./...", "hello-live"} {
		if !strings.Contains(spooled, want) {
			t.Errorf("default content-ON posture should capture tool content %q; spool: %s", want, spooled)
		}
	}
}
