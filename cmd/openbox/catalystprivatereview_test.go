package main

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestCatalystPrivateSecurityDenialReturnsToAgent(t *testing.T) {
	bin := buildTimelineIntegrationCLI(t)
	for _, provider := range []struct{ name, tool, field string }{
		{lms.Claude, "Bash", "command"},
		{lms.Codex, "exec_command", "cmd"},
		{lms.Muse, "shell", "command"},
	} {
		t.Run(provider.name, func(t *testing.T) {
			t.Parallel()
			f := newCatalystReplayFixture(t, bin, provider.name, true)
			f.blockPreviousDefaults(t)
			// Use the existing guarded-reference test's generated secret-shaped
			// marker. Only the hook sees the attempted action.
			marker := "gh" + "p_" + strings.Repeat("Zq9Lm2", 6)
			out := f.invoke(t, "PreToolUse", map[string]any{"tool_name": provider.tool,
				"tool_input": map[string]string{provider.field: "echo " + marker}, "tool_use_id": "private-read"})
			// A bundled ATR denial from a complete scan goes to the acting
			// agent's review even when its evidence is private: the agent
			// sees the rule, never the withheld content, and no human
			// prompt opens.
			reason := wireDenial(t, out)
			if !strings.Contains(reason, "ATR-2026-00150") || !strings.Contains(reason, ": catalyst-review ") ||
				strings.Contains(reason, marker) || strings.Contains(reason, "Human approval") {
				t.Fatalf("private security refusal: %s", reason)
			}
		})
	}
}

func TestSessionListHookExplainsCrossSessionAccess(t *testing.T) {
	bin := buildTimelineIntegrationCLI(t)
	for _, provider := range []struct{ name, tool, field string }{
		{lms.Claude, "Bash", "command"},
		{lms.Codex, "exec_command", "cmd"},
		{lms.Muse, "shell", "command"},
	} {
		t.Run(provider.name, func(t *testing.T) {
			t.Parallel()
			f := newCatalystReplayFixture(t, bin, provider.name, true)
			out := f.invoke(t, "PreToolUse", map[string]any{"tool_name": provider.tool,
				"tool_input": map[string]string{provider.field: "openbox session list --json"}, "tool_use_id": "session-list"})
			reason := wireDenial(t, out)
			if !strings.Contains(reason, "self-protection/session-commands") || !strings.Contains(reason, "sessions across projects") ||
				!strings.Contains(reason, "openbox session show") || strings.Contains(reason, "acknowledge or change") {
				t.Fatalf("session list refusal = %s", reason)
			}
		})
	}
}
