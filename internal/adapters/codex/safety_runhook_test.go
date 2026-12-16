package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// atrFixtureCredential generates an inert credential-shaped test value.
func atrFixtureCredential() string { return "gh" + "p_" + strings.Repeat("Zq9Lm2", 6) }

func safetyBash(sid, cwd, cmd, callID string) string {
	b, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": sid, "turn_id": "turn-1", "cwd": cwd,
		"model": "gpt-5.3-codex", "permission_mode": "default", "tool_name": "Bash", "tool_use_id": callID,
		"tool_input": map[string]string{"command": cmd}, "transcript_path": nil})
	return string(b)
}

func safetyPrompt(sid, cwd, prompt, agentID string) string {
	m := map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": sid, "turn_id": "turn-1", "cwd": cwd,
		"model": "gpt-5.3-codex", "permission_mode": "default", "prompt": prompt, "transcript_path": nil}
	if agentID != "" {
		m["agent_id"], m["agent_type"] = agentID, "worker"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// TestATRStandaloneDenialOnCodex pins the harness permission decision and
// proves a standalone ATR denial creates no pending human approval.
func TestATRStandaloneDenialOnCodex(t *testing.T) {
	home := standaloneHookEnv(t)
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	armEgressTripwire(t)
	cwd := t.TempDir()
	const sid = "0195c7e4-2222-7000-8000-000000000001"
	token := atrFixtureCredential()
	out, _ := runHook(t, "PreToolUse", safetyBash(sid, cwd, "echo "+token, "call_1"))
	if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "ATR-") ||
		strings.Contains(out, token) || strings.Contains(out, "allow S-") {
		t.Fatalf("PreToolUse answered %q, want content-free ATR denial", out)
	}
	recs, err := store.ReadAll(store.Dir(home), time.Time{})
	if err != nil || len(recs) == 0 || recs[0].Provider != "codex" {
		t.Fatalf("findings = %+v, %v; want a Codex ATR record", recs, err)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(home), "pending", sid+".json")); !os.IsNotExist(err) {
		t.Fatalf("ATR created pending human approval: %v", err)
	}
	assertSpoolEmpty(t, DefaultSpoolDir())
}

// TestCodexSubagentPromptIsNotScannedAsDeveloperInput: Codex marks a
// subagent's prompt with agent_id. That text came from the parent agent, so it
// neither answers a finding nor receives developer-prompt safety treatment.
func TestCodexSubagentPromptIsNotScannedAsDeveloperInput(t *testing.T) {
	standaloneHookEnv(t)
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	token := atrFixtureCredential()
	cwd := t.TempDir()
	const sid = "0195c7e4-3333-7000-8000-000000000001"
	runHook(t, "PreToolUse", safetyBash(sid, cwd, "echo "+token, "call_1"))

	out, _ := runHook(t, "UserPromptSubmit", safetyPrompt(sid, cwd, "allow S-1 once", "agent-7"))
	if strings.Contains(out, "allowed for this exact call") {
		t.Fatalf("a subagent prompt allowed a safety block: %q", out)
	}
	out, _ = runHook(t, "PreToolUse", safetyBash(sid, cwd, "echo "+token, "call_2"))
	if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "ATR-") {
		t.Fatalf("retry after a subagent prompt = %q, want the same ATR denial", out)
	}
	if out, _ := runHook(t, "UserPromptSubmit", safetyPrompt(sid, cwd, "deploy with AKIAIOSFODNN7EXAMPLE", "agent-7")); strings.Contains(out, "held this prompt") {
		t.Fatalf("a subagent prompt was held as if typed: %q", out)
	}
}

// The privacy-only flag does not disclose the pasted value or demand an approval.
func TestSafetyCodexPrivatePromptDoesNotDiscloseTheCredential(t *testing.T) {
	standaloneHookEnv(t)
	fixtureKey := "AK" + "IA" + strings.Repeat("X7", 8)
	out, _ := runHook(t, "UserPromptSubmit", safetyPrompt("0195c7e4-4444-7000-8000-000000000001", t.TempDir(), "deploy with "+fixtureKey, ""))
	if strings.Contains(out, fixtureKey) || strings.Contains(out, "allow S-") {
		t.Fatalf("typed-prompt response disclosed a credential or requested approval: %q", out)
	}
	assertSpoolEmpty(t, DefaultSpoolDir())
}
