package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestSessionPeersListsLiveSessionsByRepository(t *testing.T) {
	isolateHome(t)
	root := seedDemoSession(t, "sess-a")
	s, err := multiplayerStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Touch(goalScopeOf(t, "sess-a")); err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "peers", "--json"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb)
	}
	var doc peersOutput
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if !doc.Enabled || len(doc.Repos) != 1 || len(doc.Repos[0].Sessions) != 1 {
		t.Fatalf("doc: %+v", doc)
	}
	got := doc.Repos[0].Sessions[0]
	if got.SessionID != "sess-a" || got.Checkout != root || got.Goal != "rework the OpenBox login page" || len(got.Restrictions) != 3 || got.Tool != "Claude Code" {
		t.Fatalf("session: %+v", got)
	}
	a, out, _ = testApp(nil)
	if code := a.run([]string{"session", "peers"}); code != exitOK || !strings.Contains(out.String(), "Claude Code sess-a") {
		t.Fatalf("text: %d %s", code, out)
	}
}

func TestSessionHandoffCopiesGoalAndRestrictions(t *testing.T) {
	isolateHome(t)
	root := seedDemoSession(t, "sess-from")
	to := goalScope(t, "sess-to", root)
	if _, err := constraints.QueuePrompt(to, "carry on"); err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "handoff", "--from", "sess-from", "--to", "sess-to", "--json"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb)
	}
	var doc handoffOutput
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if !doc.GoalSet || doc.Goal != "rework the OpenBox login page" || len(doc.Added) != 3 {
		t.Fatalf("doc: %+v", doc)
	}
	st, _ := constraints.Load(to)
	if st.EffectiveGoal().Text != "rework the OpenBox login page" || len(st.AllConstraints()) != 3 {
		t.Fatalf("target: %+v", st.EffectiveGoal())
	}
}

func TestSessionHandoffUsage(t *testing.T) {
	isolateHome(t)
	a, _, errb := testApp(nil)
	if code := a.run([]string{"session", "handoff", "--from", "x"}); code == exitOK || !strings.Contains(errb.String(), "usage: openbox session handoff") {
		t.Fatalf("exit %d: %s", code, errb)
	}
}
