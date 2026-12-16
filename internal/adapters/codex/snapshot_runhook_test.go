package codex

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/snapshot"
)

// gitWorkTreeWithEdit is a work tree with one commit and an uncommitted edit.
func gitWorkTreeWithEdit(t *testing.T) string {
	t.Helper()
	for _, field := range os.Environ() {
		name, _, _ := strings.Cut(field, "=")
		if name == "GIT_CONFIG_COUNT" || strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	repo := t.TempDir()
	if canon, err := filepath.EvalSymlinks(repo); err == nil {
		repo = canon
	}
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
			"GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("committed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-q", "-m", "first")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("uncommitted work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo
}

// TestCodexLocalDiscardRunsOnASnapshot: through Codex's own PreToolUse hook, a
// git discard in a real work tree is let through with a snapshot taken, and
// a discard chained to a push is outside backup coverage.
func TestCodexLocalDiscardRunsOnASnapshot(t *testing.T) {
	home := standaloneHookEnv(t)
	t.Setenv("OPENBOX_SAFETY_PRESET", "lockdown")
	repo := gitWorkTreeWithEdit(t)
	const sid = "0195c7e4-5555-7000-8000-000000000001"

	out, _ := runHook(t, "PreToolUse", safetyBash(sid, repo, "git checkout -- .", "call_snap"))
	if strings.Contains(out, "deny") || strings.Contains(out, "OpenBox safety") {
		t.Fatalf("a snapshotted discard was stopped on Codex: %q", out)
	}
	snaps, err := snapshot.List(home)
	if err != nil || len(snaps) != 1 || snaps[0].ToolUseID != "call_snap" || snaps[0].Session == "" {
		t.Fatalf("snapshots = %+v (%v)", snaps, err)
	}

	runHook(t, "PreToolUse", safetyBash(sid, repo, "git reset --hard && git push origin main", "call_push"))
	if snaps, _ := snapshot.List(home); len(snaps) != 1 {
		t.Fatalf("a snapshot was taken for an unsupported compound call: %d", len(snaps))
	}
}
