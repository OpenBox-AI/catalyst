package muse

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitRepo creates an empty repository and returns its path.
func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	return repo
}

// sessionStartIn is a SessionStart payload naming cwd as the session's directory.
func sessionStartIn(t *testing.T, cwd string) string {
	t.Helper()
	return strings.ReplaceAll(fixture(t, "session-start-startup", "s-git-hooks"), `"/tmp/proj"`, `"`+cwd+`"`)
}

// A Muse session sets up commit stamping in its repository on SessionStart,
// the same as Claude Code and Codex, so a commit it makes carries the session.
func TestSessionStartInstallsCommitHooks(t *testing.T) {
	setHookEnv(t)
	repo := gitRepo(t)

	_, stderr := runHook(t, "SessionStart", sessionStartIn(t, repo))

	for _, hook := range []string{"prepare-commit-msg", "post-commit"} {
		if _, err := os.Stat(filepath.Join(repo, ".git", "hooks", hook)); err != nil {
			t.Errorf("%s not installed on SessionStart: %v; stderr=%s", hook, err, stderr)
		}
	}
}

// A payload without an absolute cwd names no repository: git would otherwise
// resolve the hook process's own directory and install hooks there.
func TestSessionStartWithoutAnAbsoluteCwdInstallsNothing(t *testing.T) {
	setHookEnv(t)
	repo := gitRepo(t)
	payload := sessionStartIn(t, "")
	t.Chdir(repo)

	runHook(t, "SessionStart", payload)

	if _, err := os.Stat(filepath.Join(repo, ".git", "hooks", "prepare-commit-msg")); !os.IsNotExist(err) {
		t.Errorf("hooks installed into the process's own directory for an empty cwd: %v", err)
	}
}
