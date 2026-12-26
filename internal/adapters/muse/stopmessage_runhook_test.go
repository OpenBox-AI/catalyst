package muse

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
)

func TestStopMessage_Muse(t *testing.T) {
	session := func(t *testing.T, personal bool) hookflowtest.StopSession {
		s := newMuseReviewSession(t, "sess-stop-message")
		autonomousOff(t)
		hookflowtest.GuidedRouting(t)
		if personal {
			t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
		}
		if devconfig.Standalone() != personal {
			t.Fatalf("Personal mode is %t", !personal)
		}
		hold := func(id string) string { return s.apiEdit(s.sid, id, "/v2/login") }
		// The first hold gives the agent its correction and asks nothing.
		correct := func() {
			out, _ := runHook(t, "PreToolUse", hold("corrected"))
			first := denyReasonOf(t, out)
			if !strings.Contains(first, "Do this instead: ") || catalystChatLabel.MatchString(first) {
				t.Fatalf("the first hold is not a correction: %s", first)
			}
		}
		return hookflowtest.StopSession{Correct: correct, Scope: museScope(t, s.sid, s.root), Provider: provider, Cwd: s.root, MaxReason: maxReasonBytes,
			Hold: func(id string) string { return s.chatHold(hold(id)) },
			Stop: func(active bool, last string) string {
				out, _ := runHook(t, "Stop", payload("Stop", s.sid, s.root, map[string]any{"stop_hook_active": active, "last_assistant_message": last}))
				if len(out) >= maxStdoutBytes {
					t.Fatalf("%d bytes of output", len(out))
				}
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

// A Stop message that comes back as a prompt is OpenBox's own text, so it is
// not recorded as something the developer said.
func TestReturnedStopMessageIsNotRecorded_Muse(t *testing.T) {
	const sid = "sess-stop-text"
	s := newMuseReviewSession(t, sid)
	autonomousOff(t)
	hookflowtest.GuidedRouting(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	hold := s.apiEdit(sid, "held", "/v2/login")
	runHook(t, "PreToolUse", hold)
	s.chatHold(hold)
	out, _ := runHook(t, "Stop", payload("Stop", sid, s.root, map[string]any{"last_assistant_message": "Waiting."}))
	var stop struct{ Reason string }
	const mark = "`src/api/auth.ts`"
	if err := json.Unmarshal([]byte(out), &stop); err != nil || !strings.Contains(stop.Reason, mark) {
		t.Fatalf("no Stop message: %q", out)
	}
	sent := func(turn, text, mark string) bool {
		before := len(s.core.Inbox())
		s.prompt(turn, "", text)
		events := s.core.Inbox()[before:]
		if len(events) == 0 {
			t.Fatal("the prompt was not reported at all; the case proves nothing")
		}
		return slices.ContainsFunc(events, func(r fakecore.Received) bool { return strings.Contains(string(r.Raw), mark) })
	}
	if sent("t2", stop.Reason, mark) {
		t.Error("the Stop message was recorded as a prompt")
	}
	if !sent("t3", "Please continue with the ordinary-marker work.", "ordinary-marker") {
		t.Error("the developer's own prompt is not recorded")
	}
}
