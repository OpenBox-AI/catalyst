package codex

import (
	"encoding/json"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
)

func TestActionHistory_Codex(t *testing.T) {
	s := newCodexReviewSession(t, "action-history")
	event := func(hook string, extra map[string]any) string {
		extra["hook_event_name"], extra["session_id"], extra["cwd"] = hook, s.sid, s.w.root
		raw, _ := json.Marshal(extra)
		return string(raw)
	}
	// Codex reports a failed command with the same hook as any other.
	hookflowtest.ActionHistory{Scope: goalScope(t, s.sid, s.w.root), Root: s.w.root, File: "example-fe/setup-tool.sh", Failed: "PostToolUse",
		Hook: func(hook, payload string) string { out, _ := runHook(t, hook, payload); return out },
		Event: func(hook, id, command string) string {
			ev := map[string]any{"turn_id": "t1", "tool_name": "Bash", "tool_use_id": id, "tool_input": map[string]string{"command": command}}
			if hook == "PostToolUse" {
				ev["tool_response"] = "Process exited with code 1"
			}
			return event(hook, ev)
		},
		Denied: func(out string) bool {
			decision, _, _ := parsePreToolUse(t, []byte(out))
			return decision == codexDecisionDeny
		},
		Core: func(verdict string) { serveVerdictServer(t, verdict) },
		End:  event("SessionEnd", map[string]any{"reason": "other"}),
	}.Run(t)
}
