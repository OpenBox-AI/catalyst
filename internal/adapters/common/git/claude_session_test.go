package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A session started in the main checkout commits in a worktree under it: the
// registry cannot match the two folders, and the session's own variable can.
func TestResolve_ClaudeSessionIDResolvesAWorktreeCommit(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if err := WriteSessionRecord(dir, "cc-main", "/repo", "claude-code", now); err != nil {
		t.Fatal(err)
	}
	worktree := "/repo/.claude/worktrees/fix"
	env := map[string]string{}
	r := SessionResolver{Getenv: func(k string) string { return env[k] }, SessionDir: dir, Now: func() time.Time { return now }}

	if got := r.ResolveDetailed(worktree); len(got) != 0 {
		t.Fatalf("without the variable the registry alone resolved %v; this test no longer shows the gap", got)
	}
	env[EnvClaudeSessionID] = "0195c7e4-4444-7000-8000-00000000beef"
	got := r.ResolveDetailed(worktree)
	if len(got) != 1 || got[0].ID != "0195c7e4-4444-7000-8000-00000000beef" || got[0].Tier != TierClaudeEnv || got[0].Tool != "claude-code" {
		t.Fatalf("ResolveDetailed = %+v, want the Claude Code session from its variable", got)
	}
}

func TestResolve_CodexThreadIDOutranksClaudeSessionID(t *testing.T) {
	env := map[string]string{EnvCodexThreadID: "th-1", EnvClaudeSessionID: "cc-1", EnvSession: "explicit"}
	r := SessionResolver{Getenv: func(k string) string { return env[k] }}
	got := r.ResolveDetailed("/wt")
	if len(got) != 1 || got[0].ID != "th-1" || got[0].Tool != "codex" {
		t.Fatalf("ResolveDetailed = %+v, want the Codex thread first, as attestProvider reads it", got)
	}
	delete(env, EnvCodexThreadID)
	if got := r.ResolveDetailed("/wt"); len(got) != 1 || got[0].ID != "cc-1" {
		t.Fatalf("ResolveDetailed = %+v, want the Claude Code session over OPENBOX_SESSION", got)
	}
}

// End to end in a real git worktree: an agent commit is stamped, a hand
// commit (no session variable, no live session for that folder) is not.
func TestPrepareCommitMsg_StampsAClaudeCommitInAWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	main := t.TempDir()
	g := Git{Dir: main}
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "root"},
		{"worktree", "add", "-q", filepath.Join(main, ".claude", "worktrees", "fix")},
	} {
		if _, err := g.run(args...); err != nil {
			t.Skipf("git %v: %v", args, err)
		}
	}
	wt := Git{Dir: filepath.Join(main, ".claude", "worktrees", "fix")}
	registry := t.TempDir()
	if err := WriteSessionRecord(registry, "cc-main", main, "claude-code", time.Now()); err != nil {
		t.Fatal(err)
	}

	stamp := func(name string, env map[string]string) []string {
		msg := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(msg, []byte("fix: something\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := SessionResolver{Getenv: func(k string) string { return env[k] }, SessionDir: registry}
		if _, err := wt.RunPrepareCommitMsg([]string{msg}, r, t.Logf); err != nil {
			t.Fatalf("prepare-commit-msg: %v", err)
		}
		got, err := wt.ReadTrailers(msg)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if got := stamp("agent", map[string]string{EnvClaudeSessionID: "cc-worktree"}); len(got) != 1 || got[0] != "cc-worktree" {
		t.Fatalf("agent commit trailers = %v, want [cc-worktree]", got)
	}
	if got := stamp("hand", nil); len(got) != 0 {
		t.Fatalf("hand commit trailers = %v, want none", got)
	}
}
