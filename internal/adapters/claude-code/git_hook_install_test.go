package claudecode

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A Bash call about to run git in a repository the session did not start in
// sets that repository's commit hooks up before it runs, with no setting.
func TestRunHook_PreToolUseInstallsCommitHooksWhereGitRuns(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	setupConfigChangeEnv(t)
	serveVerdict(t, `{"verdict":"allow"}`)
	t.Setenv("OPENBOX_INSTALL_GIT_HOOK", "false") // no longer an opt-out

	parent := t.TempDir()
	repo := filepath.Join(parent, "sibling")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}

	input, _ := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse", "session_id": "cc-install-1", "cwd": parent,
		"tool_name": "Bash", "tool_input": map[string]string{"command": "git -C sibling status"},
	})
	var stderr bytes.Buffer
	RunHook("PreToolUse", strings.NewReader(string(input)), &bytes.Buffer{}, log.New(&stderr, "", 0))

	for _, hook := range []string{"prepare-commit-msg", "post-commit"} {
		if _, err := os.Stat(filepath.Join(repo, ".git", "hooks", hook)); err != nil {
			t.Errorf("%s not installed in the repository git runs in: %v; stderr=%s", hook, err, stderr.String())
		}
	}
}
