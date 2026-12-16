package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// session show names the checker pinned for the session, so the app can say
// which model checked it.
func TestSessionShowNamesThePinnedChecker(t *testing.T) {
	isolateHome(t)
	opus := lms.Selection{Provider: lms.Claude, Model: "claude-opus-5-5", Effort: "high"}
	v := viewOf(sessionRef{tool: lms.Codex, state: constraints.State{SessionID: "s", Selection: opus}})
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"inference":{"provider":"claude-code","model":"claude-opus-5-5","effort":"high"}`) {
		t.Fatalf("session view lacks the pinned checker: %s", b)
	}
	for _, unpinned := range []lms.Selection{{}, {Reason: "choose which tool checks muse sessions"}} {
		b, _ = json.Marshal(viewOf(sessionRef{tool: lms.Muse, state: constraints.State{SessionID: "s", Selection: unpinned}}))
		if strings.Contains(string(b), `"inference"`) {
			t.Fatalf("no checker pinned, yet the view names one: %s", b)
		}
	}
}
