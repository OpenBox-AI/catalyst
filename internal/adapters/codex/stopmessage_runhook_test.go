package codex

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
)

func TestStopMessage_Codex(t *testing.T) {
	session := func(t *testing.T, personal bool) hookflowtest.StopSession {
		s := newCodexReviewSession(t, "sess-stop-message")
		autonomousOff(t)
		hookflowtest.GuidedRouting(t)
		if personal {
			t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
		}
		if devconfig.Standalone() != personal {
			t.Fatalf("Personal mode is %t", !personal)
		}
		hold := func(id string) string { return s.backendPatch("", id, "organization") }
		// The first hold gives the agent its correction and asks nothing.
		correct := func() {
			out, _ := runHook(t, "PreToolUse", hold("corrected"))
			_, first, _ := parsePreToolUse(t, []byte(out))
			if !strings.Contains(first, "Do this instead: ") || catalystChatLabel.MatchString(first) {
				t.Fatalf("the first hold is not a correction: %s", first)
			}
		}
		return hookflowtest.StopSession{Correct: correct, Scope: goalScope(t, s.sid, s.w.root), Provider: provider, Cwd: s.w.root, MaxReason: maxStopReasonBytes,
			Hold: func(id string) string { label, _ := s.chatHold(hold(id)); return label },
			Stop: func(active bool, last string) string {
				b, _ := json.Marshal(map[string]any{"hook_event_name": "Stop", "session_id": s.sid, "cwd": s.w.root, "turn_id": "t1", "stop_hook_active": active, "last_assistant_message": last})
				out, _ := runHook(t, "Stop", string(b))
				return out
			}}
	}
	for _, personal := range []bool{false, true} {
		name := "team mode"
		if personal {
			name = "Personal mode"
		}
		t.Run(name, func(t *testing.T) {
			t.Run("one message", func(t *testing.T) { hookflowtest.OneStopMessage(t, session(t, personal)) })
			t.Run("many questions", func(t *testing.T) { hookflowtest.ManyQuestionsAtStop(t, session(t, personal)) })
			t.Run("locked state", func(t *testing.T) { hookflowtest.StopWithLockedState(t, session(t, personal)) })
		})
	}
	t.Run("switch off", func(t *testing.T) {
		s := session(t, false)
		t.Setenv(devconfig.EnvGuidedRouting, "off")
		s.Hold("held")
		if out := s.Stop(false, "Waiting."); out != "" {
			t.Fatalf("a waiting question held the Stop: %q", out)
		}
	})
}
