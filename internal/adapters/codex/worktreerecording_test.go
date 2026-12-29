package codex

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
)

func codexWorktree(t *testing.T, home string) string {
	t.Helper()
	root := filepath.Join(home, "worktrees", "slot", "repo")
	addDetachedCheckout(t, root)
	return root
}

func addDetachedCheckout(t *testing.T, root string) {
	t.Helper()
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(name), "GIT_") {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	repo := gitWorkTreeWithEdit(t)
	cmd := exec.Command("git", "-C", repo, "worktree", "add", "--detach", root, "HEAD")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v: %s", err, out)
	}
	if err := os.Mkdir(filepath.Join(root, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestVerifiedCodexWorktreeRequiresCheckoutBelowWorktrees(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	for _, name := range []string{"worktrees", "worktrees-backup"} {
		root := filepath.Join(home, name)
		addDetachedCheckout(t, root)
		if verifiedCodexWorktree(root) || verifiedCodexWorktree(filepath.Join(root, "nested")) {
			t.Errorf("accepted checkout at %q", name)
		}
	}
}

func TestVerifiedCodexWorktree(t *testing.T) {
	home := filepath.Join(t.TempDir(), "custom home")
	t.Setenv("CODEX_HOME", home)
	root := codexWorktree(t, home)
	base := filepath.Join(home, "worktrees")
	plain := filepath.Join(base, "ordinary")
	if out, err := exec.Command("git", "init", "-q", plain).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	stale := filepath.Join(base, "stale")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	link, err := os.ReadFile(filepath.Join(root, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, ".git"), link, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_WORK_TREE", plain)
	t.Setenv("GIT_DIR", filepath.Join(plain, ".git"))
	t.Setenv("GIT_COMMON_DIR", filepath.Join(plain, ".git"))
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.worktree")
	t.Setenv("GIT_CONFIG_VALUE_0", plain)
	for _, dir := range []string{root, filepath.Join(root, "nested")} {
		if !verifiedCodexWorktree(dir) {
			t.Errorf("rejected detached checkout %q", dir)
		}
	}
	if runtime.GOOS == "windows" && !verifiedCodexWorktree(strings.ToUpper(root)) {
		t.Error("rejected equivalent Windows path")
	}
	for _, dir := range []string{home, base, plain, stale, filepath.Join(root, "missing"), filepath.Join(base, "slot")} {
		if verifiedCodexWorktree(dir) {
			t.Errorf("accepted unverified directory %q", dir)
		}
	}
	t.Cleanup(gitexec.SetForTest(filepath.Join(t.TempDir(), "git")))
	if verifiedCodexWorktree(root) {
		t.Error("accepted checkout with unavailable Git")
	}
}

func TestVerifiedCodexWorktreeAliases(t *testing.T) {
	home := t.TempDir()
	root := codexWorktree(t, home)
	alias := filepath.Join(t.TempDir(), "alias")
	link := func(target, path string) {
		t.Helper()
		if runtime.GOOS == "windows" {
			if out, err := exec.Command("cmd", "/d", "/c", "mklink", "/J", path, target).CombinedOutput(); err != nil {
				t.Fatalf("junction: %v: %s", err, out)
			}
		} else if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
	}
	link(home, alias)
	t.Setenv("CODEX_HOME", alias)
	if !verifiedCodexWorktree(root) || !verifiedCodexWorktree(filepath.Join(alias, "worktrees", "slot", "repo")) {
		t.Error("rejected aliased Codex home")
	}

	privateHome := t.TempDir()
	private := codexWorktree(t, filepath.Join(privateHome, "sessions"))
	t.Setenv("CODEX_HOME", privateHome)
	redirect := filepath.Join(privateHome, "worktrees")
	link(filepath.Join(privateHome, "sessions", "worktrees"), redirect)
	if verifiedCodexWorktree(private) || verifiedCodexWorktree(filepath.Join(redirect, "slot", "repo")) {
		t.Error("accepted worktrees redirected into private data")
	}
}
