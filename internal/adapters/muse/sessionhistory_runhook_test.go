package muse

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
)

func TestSessionHistory_Muse(t *testing.T) {
	s := newMuseReviewSession(t, "session-history")
	hookflowtest.SessionHistory{Scope: museScope(t, s.sid, s.root), Root: s.root, Failed: "PostToolUseFailure", End: payload("SessionEnd", s.sid, s.root, map[string]any{"reason": "other"}),
		Start: payload("SessionStart", s.sid, s.root, map[string]any{"source": "startup"}),
		Hook:  func(hook, payload string) string { out, _ := runHook(t, hook, payload); return out },
		Event: func(hook, id, command string) string {
			ev := map[string]any{"tool_name": "bash", "tool_use_id": id, "tool_input": map[string]string{"command": command}}
			switch hook {
			case "PostToolUse":
				ev["tool_response"] = map[string]string{"stdout": ""}
			case "PostToolUseFailure":
				ev["error"] = "exit status 1"
			}
			return payload(hook, s.sid, s.root, ev)
		},
		Denied: func(out string) bool { return strings.Contains(out, `"deny"`) },
		Core:   func(verdict string) { serveCore(t, fakecore.Script{Default: verdict}) },
	}.Run(t)
}
