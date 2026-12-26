package claudecode

import (
	"encoding/json"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
)

func TestActionHistory_Claude(t *testing.T) {
	s := newClaudeReviewSession(t, "action-history")
	hookflowtest.ActionHistory{Scope: goalScope(t, s.sid, s.w.root), Root: s.w.root, File: "example-fe/setup-tool.sh", Failed: "PostToolUseFailure",
		Hook: func(hook, payload string) string { return runHookOut(t, hook, payload) },
		Event: func(hook, id, command string) string {
			ev := map[string]any{"hook_event_name": hook, "session_id": s.sid, "cwd": s.w.root, "tool_name": "Bash", "tool_use_id": id,
				"tool_input": map[string]string{"command": command}}
			switch hook {
			case "PostToolUse":
				ev["tool_response"] = map[string]string{"stdout": "", "stderr": ""}
			case "PostToolUseFailure":
				ev["error"] = "exit status 1"
			}
			raw, _ := json.Marshal(ev)
			return string(raw)
		},
		Denied: func(out string) bool { decision, _ := denyOf(t, out); return decision == ccDecisionDeny },
		Core:   func(verdict string) { url, _ := serveEvaluate(t, verdict, 200, 0); evalCreds(t, url) },
		End:    sessionEndPayload(s.sid, "other"),
	}.Run(t)
}
