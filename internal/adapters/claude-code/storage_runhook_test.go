//go:build darwin || linux

package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

// The real hook binary's path for storage cleanup on Claude Code: SessionStart
// tells the agent its scratch folder and exports TMPDIR, a Bash call that
// creates a temporary folder is recorded between PreToolUse and PostToolUse,
// and Stop asks once to remove it.
func TestStorageCleanupThroughTheClaudeCodeHooks(t *testing.T) {
	goalHookEnv(t, true)
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_PROJECT_DIR", repo)
	envFile := filepath.Join(t.TempDir(), "claude-env.sh")
	t.Setenv("CLAUDE_ENV_FILE", envFile)
	const sid = "sess-storage"
	cwd, _ := json.Marshal(repo)

	out := runHookOut(t, "SessionStart", `{"hook_event_name":"SessionStart","session_id":"`+sid+`","cwd":`+string(cwd)+`,"source":"startup"}`)
	lines := hookLines(t, out)
	if len(lines) != 1 {
		t.Fatalf("SessionStart wrote %d lines: %q", len(lines), out)
	}
	ctx, _ := lines[0]["hookSpecificOutput"].(map[string]any)["additionalContext"].(string)
	if !strings.Contains(ctx, "keep scratch files for this session") {
		t.Fatalf("no scratch note in %q", ctx)
	}
	if b, _ := os.ReadFile(envFile); !strings.HasPrefix(string(b), "export TMPDIR='") {
		t.Fatalf("env file = %q", b)
	}

	made := filepath.Join(t.TempDir(), "agent-build")
	cmd, _ := json.Marshal("mkdir " + made)
	pre := `{"hook_event_name":"PreToolUse","session_id":"` + sid + `","cwd":` + string(cwd) + `,"tool_name":"Bash","tool_use_id":"tu1","tool_input":{"command":` + string(cmd) + `}}`
	runHookOut(t, "PreToolUse", pre)
	if err := os.Mkdir(made, 0o700); err != nil {
		t.Fatal(err)
	}
	post := `{"hook_event_name":"PostToolUse","session_id":"` + sid + `","cwd":` + string(cwd) + `,"tool_name":"Bash","tool_use_id":"tu1","tool_input":{"command":` + string(cmd) + `},"tool_response":{"stdout":"","stderr":""}}`
	runHookOut(t, "PostToolUse", post)

	home, _ := devconfig.Home()
	sess, err := storage.Open(home).Session(provider, sid)
	if err != nil || sess == nil || len(sess.Entries) != 1 || !strings.HasSuffix(sess.Entries[0].Path, "agent-build") {
		t.Fatalf("ledger = %+v %v", sess, err)
	}

	stop := runHookOut(t, "Stop", `{"hook_event_name":"Stop","session_id":"`+sid+`","cwd":`+string(cwd)+`,"stop_hook_active":false,"last_assistant_message":"done"}`)
	if devconfig.Standalone() {
		t.Skip("Personal mode queues the request instead of holding the Stop")
	}
	var block struct{ Decision, Reason string }
	if err := json.Unmarshal([]byte(strings.TrimSpace(stop)), &block); err != nil || block.Decision != "block" || !strings.Contains(block.Reason, "agent-build") {
		t.Fatalf("Stop = %q", stop)
	}
	if again := runHookOut(t, "Stop", `{"hook_event_name":"Stop","session_id":"`+sid+`","cwd":`+string(cwd)+`,"stop_hook_active":false,"last_assistant_message":"done"}`); strings.Contains(again, "agent-build") {
		t.Fatalf("asked twice: %q", again)
	}
}
