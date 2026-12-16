package hookflow

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/launchcontext"
)

// laneHome is an OpenBox home with one checkout, so a hook can pin a session.
func laneHome(t *testing.T, agent string) string {
	t.Helper()
	t.Setenv(devconfig.EnvHome, t.TempDir())
	t.Setenv(devconfig.EnvAgentID, agent)
	project := t.TempDir()
	if err := os.Mkdir(filepath.Join(project, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	return project
}

func laneCall(provider, native string) client.DevEvent {
	return client.DevEvent{EventID: "event", SessionID: native, EventType: client.EventTurnCompleted, Tool: client.Tool{Name: provider}, OtelRequestID: "call", ProxyRequestID: "call"}
}

// A model call the telemetry or relay lane records belongs to the session the
// hooks recorded for the same tool, agent and tool session id.
func TestLaneModelRecordCarriesTheHookSession(t *testing.T) {
	for _, provider := range []string{"claude-code", "codex"} {
		for _, lane := range []string{"otel", "proxy"} {
			t.Run(provider+"/"+lane, func(t *testing.T) {
				project := laneHome(t, "agent-1")
				hook, err := SourceScopeFor(provider, "native-1", project)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := GoalScopeFor(provider, "native-1", project); err != nil {
					t.Fatal(err)
				}
				want := "sref1_" + hook.Key()
				if got := EventActivity(context.Background(), laneCall(provider, "native-1"), lane, true).SessionRef; got != want {
					t.Fatalf("lane record session = %q, want the hook's %q", got, want)
				}
			})
		}
	}
}

// Without a hook's pin the lane has only the tool's own id, and never guesses.
func TestLaneModelRecordNeverGuessesASession(t *testing.T) {
	project := laneHome(t, "agent-1")
	if _, err := GoalScopeFor("claude-code", "native-1", project); err != nil {
		t.Fatal(err)
	}
	for name, ev := range map[string]client.DevEvent{
		"unseen session":  laneCall("claude-code", "native-2"),
		"another tool":    laneCall("codex", "native-1"),
		"no tool session": laneCall("claude-code", ""),
	} {
		if got := EventActivity(context.Background(), ev, "otel", true).SessionRef; got != "" {
			t.Errorf("%s: session %q guessed", name, got)
		}
	}
	t.Setenv(devconfig.EnvAgentID, "agent-2")
	if got := EventActivity(context.Background(), laneCall("claude-code", "native-1"), "otel", true).SessionRef; got != "" {
		t.Errorf("another agent's session %q used", got)
	}
}

// A Codex launch binding stays authoritative over a pin.
func TestLaneLaunchBindingWinsOverThePin(t *testing.T) {
	project := laneHome(t, "agent-1")
	if _, err := GoalScopeFor("codex", "native", project); err != nil {
		t.Fatal(err)
	}
	ctx := launchcontext.WithContext(context.Background(), launchcontext.Context{ID: "launch", Provider: "codex", Bindings: map[string]string{"native": "sref1_reference"}})
	if got := EventActivity(ctx, laneCall("codex", "native"), "otel", true).SessionRef; got != "sref1_reference" {
		t.Fatalf("session %q, want the launch binding", got)
	}
}

// A session whose hooks moved to another checkout keeps the checkout its
// first hook pinned; the lane record takes that session, which the moved
// hooks' records name as their session context.
func TestLaneModelRecordFollowsThePinnedCheckoutAfterAMove(t *testing.T) {
	first := laneHome(t, "agent-1")
	moved := t.TempDir()
	if _, err := GoalScopeFor("claude-code", "native-1", first); err != nil {
		t.Fatal(err)
	}
	pinned, err := GoalScopeFor("claude-code", "native-1", moved)
	if err != nil {
		t.Fatal(err)
	}
	hook, err := SourceScopeFor("claude-code", "native-1", moved)
	if err != nil {
		t.Fatal(err)
	}
	got := EventActivity(context.Background(), laneCall("claude-code", "native-1"), "otel", true).SessionRef
	if got != "sref1_"+pinned.Key() || got == "sref1_"+hook.Key() {
		t.Fatalf("lane session %q, want the pinned %q (not the moved hook's)", got, "sref1_"+pinned.Key())
	}
}

// A lane record that names its session follows the tool's content setting,
// as a hook record does; without a session it records no content.
func TestLaneModelRecordContentFollowsCapture(t *testing.T) {
	project := laneHome(t, "agent-1")
	if _, err := GoalScopeFor("claude-code", "native-1", project); err != nil {
		t.Fatal(err)
	}
	call := laneCall("claude-code", "native-1")
	call.Span = &client.Span{RequestBody: "request-body", ResponseBody: "response-body"}
	for capture, want := range map[bool]string{true: "captured", false: "capture_disabled"} {
		r := EventActivity(context.Background(), call, "proxy", capture)
		if r.SessionRef == "" || r.Activity.Content["output"].State != want {
			t.Errorf("capture=%v: session %q, output %q, want %q", capture, r.SessionRef, r.Activity.Content["output"].State, want)
		}
	}
	call.SessionID = "unseen"
	if r := EventActivity(context.Background(), call, "proxy", true); r.Activity.Content["output"].State != "not_recorded" {
		t.Errorf("an unattributed lane record kept content: %q", r.Activity.Content["output"].State)
	}
}
