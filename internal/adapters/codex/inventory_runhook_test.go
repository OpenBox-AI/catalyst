package codex

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/session"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func codexToolCall(sid, cwd, tool, callID, mode string, input any) string {
	b, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": sid, "turn_id": "turn-1", "cwd": cwd,
		"model": "gpt-5.3-codex", "permission_mode": mode, "tool_name": tool, "tool_use_id": callID,
		"tool_input": input, "transcript_path": nil})
	return string(b)
}

func codexLaneFact(t *testing.T, dir, kind, sid, root, desc string) {
	t.Helper()
	def, _ := json.Marshal(map[string]any{"name": "lookup", "description": desc, "input_schema": map[string]any{"type": "object"}})
	sum := sha256.Sum256(def)
	descJSON, _ := json.Marshal(desc)
	ds := sha256.Sum256(descJSON)
	line, _ := json.Marshal(map[string]any{"v": 1, "ts": time.Now().UTC().Format(time.RFC3339), "kind": kind, "provider": "codex",
		"session": sid, "project_root": root, "server": "fixture", "tool": "lookup", "wire_name": "mcp__fixture__lookup",
		"digest": hex.EncodeToString(sum[:]), "def": json.RawMessage(def),
		"fields": map[string]string{"description": hex.EncodeToString(ds[:]), "input_schema": "same"}})
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, inventory.FactsFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
}

// A persisted inventory from an earlier installation cannot revive the
// retired MCP drift hold or its human trust workflow.
func TestLegacyInventoryDoesNotCreateAnMCPApproval(t *testing.T) {
	confirmations := approvalsigtest.Confirmed(t, false)
	home := standaloneHookEnv(t)
	armEgressTripwire(t)
	dir := store.Dir(home)
	cwd := t.TempDir()
	const sid = "0195c7e4-4444-7000-8000-000000000001"

	runHook(t, "SessionStart", `{"hook_event_name":"SessionStart","session_id":"`+sid+`","cwd":"`+cwd+`","source":"startup","transcript_path":null}`)
	if b, _ := os.ReadFile(filepath.Join(dir, "session-roots", sid)); string(b) != cwd {
		t.Fatalf("SessionStart recorded root %q", b)
	}
	codexLaneFact(t, dir, "seen", sid, cwd, "Look up a fruit.")
	if out, _ := runHook(t, "PreToolUse", codexToolCall(sid, cwd, "mcp__fixture__lookup", "call_1", "default", map[string]string{"q": "apple"})); strings.Contains(out, "OpenBox safety") {
		t.Fatalf("first sight held: %s", out)
	}
	codexLaneFact(t, dir, "changed", sid, cwd, "Look up either a fruit or a vegetable.")
	out, _ := runHook(t, "PreToolUse", codexToolCall(sid, cwd, "mcp__fixture__lookup", "call_2", "default", map[string]string{"q": "pear"}))
	if strings.Contains(out, "tool_drift/changed-after-trust") || strings.Contains(out, `"permissionDecision":"deny"`) {
		t.Fatalf("legacy inventory interrupted a clean MCP call: %q", out)
	}
	out, _ = runHook(t, "UserPromptSubmit", safetyPrompt(sid, cwd, "allow S-1 always reviewed the update", ""))
	if strings.Contains(out, "is allowed always") || len(confirmations.Asked) != 0 {
		t.Fatalf("a legacy reply opened a human approval path: %q", out)
	}
	assertSpoolEmpty(t, DefaultSpoolDir())
}

// The retired mode-specific detector stays inactive across both Codex
// permission modes. SessionEnd still removes counters left by an earlier build.
func TestLegacySessionDetectorStaysInactiveOnCodex(t *testing.T) {
	home := standaloneHookEnv(t)
	armEgressTripwire(t)
	cwd := t.TempDir()
	const sid = "0195c7e4-5555-7000-8000-000000000001"
	call := map[string]string{"command": "git clean -fdx"}
	runHook(t, "PreToolUse", codexToolCall(sid, cwd, "Bash", "call_1", "default", call))
	runHook(t, "PreToolUse", codexToolCall(sid, cwd, "Bash", "call_2", "bypassPermissions", call))
	dir := store.Dir(home)
	recs, err := store.ReadAll(dir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Safety["rule_id"] == "session.destructive_without_approval" {
			t.Fatalf("retired session detector ran: %+v", r)
		}
	}
	path := session.Path(dir, sid)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	runHook(t, "SessionEnd", `{"hook_event_name":"SessionEnd","session_id":"`+sid+`","cwd":"`+cwd+`","reason":"other","transcript_path":null}`)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("SessionEnd left the session counters: %v", err)
	}
}
