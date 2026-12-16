package claudecode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Through the real RunHook, harmless commands run from, or naming, a path
// that holds .claude pass, and a write that reaches the user settings file
// is not self-protection's to refuse: OpenBox's hooks live in admin-owned
// managed settings that a user-level settings file cannot switch off. Every
// assertion is on the stdout Claude Code reads.
func TestGuardedSetRunHook(t *testing.T) {
	standaloneHookEnv(t)
	userHome := t.TempDir()
	if r, err := filepath.EvalSymlinks(userHome); err == nil {
		userHome = r
	}
	t.Setenv("HOME", userHome)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	settings := filepath.Join(userHome, ".claude", "settings.json")
	checkout := filepath.Join(userHome, "code", "repo")
	worktree := filepath.Join(checkout, ".claude", "worktrees", "x")
	for p, body := range map[string]string{
		settings: `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"openbox hook claude-code PreToolUse"}]}]}}`,
		filepath.Join(checkout, ".claude", "skills", "a", "SKILL.md"):                  "x\n",
		filepath.Join(userHome, ".claude", "projects", "p", "s.jsonl"):                 "{}\n",
		filepath.Join(worktree, "src", "lib", "keep.txt"):                              "x\n",
		filepath.Join(checkout, ".claude", "worktrees", "x", ".claude", "launch.json"): "{}\n",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	allowed := []struct{ cwd, cmd string }{
		{worktree, `ls`},
		{worktree, `openbox --version`},
		{worktree, "cat > src/lib/datetime-local.ts <<'EOF'\nexport const x = 1\nEOF"},
		{worktree, `go test ./... 2>&1 | tail -5`},
		{checkout, `grep -r foo .claude/skills`},
		{checkout, `ls ~/.claude/projects | head`},
		{checkout, `grep -h usage ~/.claude/projects/p/s.jsonl`},
	}
	for i, c := range allowed {
		out := runHookOut(t, "PreToolUse", bashPreTool("guarded-set", c.cwd, c.cmd, "toolu_g"+string(rune('a'+i))))
		if strings.Contains(out, "self-protection/") || strings.Contains(out, `"permissionDecision":"deny"`) {
			t.Errorf("%s (in %s): PreToolUse answered %q, want it to pass", c.cmd, c.cwd, out)
		}
	}
	out := runHookOut(t, "PreToolUse", bashPreTool("guarded-set", checkout, "echo x > "+settings, "toolu_gz"))
	if strings.Contains(out, "self-protection/") {
		t.Errorf("a write to the user settings file: PreToolUse answered %q, want no self-protection refusal", out)
	}
}
