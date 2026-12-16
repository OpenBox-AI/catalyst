package codex

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// TestPosture_OnSessionStartOnly posture is session-scoped evidence, so it
// belongs on the session-start event and nowhere else: repeating it per tool
// call would inflate every event and invite two events in one session to
// disagree.
func TestPosture_OnSessionStartOnly(t *testing.T) {
	m := testMapper()
	p := devconfig.Posture{Enforce: true, DecisionAuthority: devconfig.DecisionAuthorityControlPlane, Adapter: "codex/1"}
	m.Posture = &p

	start, ok := m.Map(HookSessionStart, &HookEvent{SessionID: "s1", Source: "startup"})
	if !ok {
		t.Fatal("SessionStart did not map")
	}
	got, present := start.Metadata["posture"].(map[string]any)
	if !present {
		t.Fatalf("SessionStarted carries no posture: %v", start.Metadata)
	}
	if got["enforce"] != true || got["decision_authority"] != devconfig.DecisionAuthorityControlPlane {
		t.Errorf("posture did not round-trip: %v", got)
	}

	for _, hook := range []HookName{
		HookUserPromptSubmit, HookPreToolUse, HookPostToolUse, HookSessionEnd,
	} {
		ev, ok := m.Map(hook, &HookEvent{SessionID: "s1", ToolName: "Bash"})
		if !ok {
			t.Fatalf("%s did not map", hook)
		}
		if _, present := ev.Metadata["posture"]; present {
			t.Errorf("%s must not carry posture (session-scoped evidence)", hook)
		}
	}
}

// TestPosture_AbsentWhenNotSupplied with no posture supplied; every existing
// test, the conformance fixtures, and any caller that has not opted in; the
// emitted metadata is unchanged.
func TestPosture_AbsentWhenNotSupplied(t *testing.T) {
	m := testMapper() // Posture stays nil
	ev, _ := m.Map(HookSessionStart, &HookEvent{SessionID: "s1", Source: "startup"})
	if _, present := ev.Metadata["posture"]; present {
		t.Errorf("no posture should be emitted when none was resolved: %v", ev.Metadata)
	}
}

// TestCodexMandated codexMandated must key on a TOP-level requirement key.
func TestCodexMandated(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"top-level pin", "allowed_sandbox_modes = [\"read-only\"]\n", true},
		// A managed `hook codex` handler is the mandate (Codex runs it without
		// hook trust and no user config removes it); the exclusivity flag is
		// neither needed nor, on its own, enough (the same rule doctor's
		// managed row reads). OpenBox never sets the flag.
		{"exclusivity flag alone is not a mandate", "allow_managed_hooks_only = true\n", false},
		{"exclusivity flag with a managed openbox handler", "allow_managed_hooks_only = true\n\n[[hooks.PreToolUse]]\n[[hooks.PreToolUse.hooks]]\ntype = \"command\"\ncommand = \"openbox hook codex PreToolUse\"\n", true},
		{"a managed openbox handler without the flag", "[[hooks.PreToolUse]]\n[[hooks.PreToolUse.hooks]]\ntype = \"command\"\ncommand = \"\\\"/opt/openbox\\\" hook codex --managed PreToolUse\"\n", true},
		{"OpenBox's own merged block", mustMergeRequirements(t, "", testEngine), true},
		{"pins above a table", "allowed_approval_policies = [\"untrusted\"]\n\n[experimental_network]\nenabled = true\n", true},
		{"nested under [hooks]; inert", "[hooks]\nallow_managed_hooks_only = true\nallowed_sandbox_modes = [\"read-only\"]\n", false},
		{"names our hook but mandates nothing", "[hooks]\nPreToolUse = \"openbox hook codex PreToolUse\"\n", false},
		{"commented out", "# allowed_sandbox_modes = [\"read-only\"]\n", false},
		{"empty", "", false},
	}
	for _, c := range cases {
		if got := codexMandated([]byte(c.body)); got != c.want {
			t.Errorf("%s: codexMandated = %v, want %v", c.name, got, c.want)
		}
	}
}
