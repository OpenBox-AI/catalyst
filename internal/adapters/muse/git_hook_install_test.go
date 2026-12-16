package muse

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
)

// An allowed Muse bash call about to run git sets that repository's commit
// hooks up first, resolving the command from its own workdir.
func TestRunHook_PreToolUseInstallsCommitHooksWhereGitRuns(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	setHookEnv(t)
	serveCore(t, fakecore.Script{Default: allowJSON})

	parent := t.TempDir()
	repo := filepath.Join(parent, "sibling")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}

	input, _ := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse", "session_id": "mu-install-1", "tool_use_id": "call_1",
		"cwd": t.TempDir(), "tool_name": "bash",
		"tool_input": map[string]string{"command": "git -C sibling status", "workdir": parent},
	})
	var stderr bytes.Buffer
	RunHook("PreToolUse", strings.NewReader(string(input)), &bytes.Buffer{}, log.New(&stderr, "", 0))

	for _, hook := range []string{"prepare-commit-msg", "post-commit"} {
		if _, err := os.Stat(filepath.Join(repo, ".git", "hooks", hook)); err != nil {
			t.Errorf("%s not installed in the repository git runs in: %v; stderr=%s", hook, err, stderr.String())
		}
	}
}
