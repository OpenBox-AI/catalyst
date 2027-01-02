package codex

import (
	"context"
	"encoding/json"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionProtectionPolicyOffAdapter(t *testing.T) {
	alignEnv(t)
	devconfigtest.SetLocalConstraints(t, false)
	root := constraints.Canonical(t.TempDir())
	const sid = "protection-policy-off"
	scope := goalScope(t, sid, root)
	run := func(hook string, extra map[string]any) string {
		m := map[string]any{"hook_event_name": hook, "session_id": sid, "cwd": root, "turn_id": "turn1", "tool_use_id": "protection-write"}
		for k, v := range extra {
			m[k] = v
		}
		b, _ := json.Marshal(m)
		out, _ := runHook(t, hook, string(b))
		return out
	}
	if _, err := constraints.SetProtection(context.Background(), scope, 0, []string{"protected/**"}, constraints.ProtectionUntilSessionEnd); err != nil {
		t.Fatal(err)
	}
	out := run("PreToolUse", map[string]any{"tool_name": "apply_patch", "tool_input": map[string]string{"command": "*** Begin Patch\n*** Add File: protected/file\n+changed\n*** End Patch\n"}})
	if !strings.Contains(out, "Session file protection is active") {
		t.Fatalf("adapter bypassed protection with alignment off: %s", out)
	}
	// A whole-tree Git command names no protected file.
	t.Setenv("GIT_CONFIG_COUNT", "0")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	file := filepath.Join(root, "protected", "file")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "one")
	shell := func(command string) string {
		return run("PreToolUse", map[string]any{"tool_name": "Bash", "tool_input": map[string]string{"command": command}})
	}
	discards := []string{"git checkout .", "git restore .", "git reset --hard", "git stash"}
	for _, command := range discards {
		if out := shell(command); strings.Contains(out, "Session file protection is active") {
			t.Errorf("%s was held with nothing to lose: %s", command, out)
		}
	}
	if err := os.WriteFile(file, []byte("unsaved"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, command := range discards {
		if out := shell(command); !strings.Contains(out, "Session file protection is active") || !strings.Contains(out, "protected/file") {
			t.Errorf("%s passed: %s", command, out)
		}
	}
	if out := shell("apply_patch <<'EOF'\n*** Begin Patch\n*** Add File: protected/new\n+x\n*** End Patch\nEOF"); !strings.Contains(out, "Session file protection is active") {
		t.Errorf("a patch sent through the shell passed: %s", out)
	}
	// An in-place edit by Perl or Ruby names its files as sed -i does.
	for command, held := range map[string]bool{
		`perl -pi -e s/a/b/ protected/file`:         true,
		`perl -i -pe 's/a/b/' other protected/file`: true,
		`perl -i.bak -pe 's/a/b/' protected/file`:   true,
		`perl -0pi -e 's/a/b/' protected/file`:      true,
		`ruby -pi -e 'x' protected/file`:            true,
		`perl -i fix.pl protected/file`:             true,
		`perl -pi -e s/a/b/ other`:                  false,
		`perl -pe s/a/b/ protected/file`:            false,
		`perl -ne print protected/file`:             false,
		`perl -i protected/fix.pl other`:            false,
	} {
		if out := shell(command); strings.Contains(out, "Session file protection is active") != held {
			t.Errorf("%s: held %t, want %t: %s", command, !held, held, out)
		}
	}
	run("SessionStart", map[string]any{"source": "clear"})
	s, _ := constraints.Load(scope)
	if constraints.ActiveProtectionCount(s) != 0 {
		t.Fatal("adapter clear did not expire protection")
	}
	if _, err := constraints.SetProtection(context.Background(), scope, s.Protection.Revision, []string{"protected/**"}, constraints.ProtectionUntilSessionEnd); err != nil {
		t.Fatal(err)
	}
	run("SessionEnd", map[string]any{"reason": "clear"})
	s, _ = constraints.Load(scope)
	if constraints.ActiveProtectionCount(s) != 0 {
		t.Fatal("adapter end did not expire protection")
	}
}
