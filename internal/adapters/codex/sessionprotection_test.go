package codex

import (
	"context"
	"encoding/json"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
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
