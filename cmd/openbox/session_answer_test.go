package main

import (
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func openDemoAsk(t *testing.T, sid string) constraints.AskRecord {
	t.Helper()
	seedDemoSession(t, sid)
	var rec constraints.AskRecord
	if _, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error {
		rec = constraints.OpenAsk(s, constraints.AskRecord{RuleUID: "r", RuleRevisionUID: "v", Label: "validate-inputs",
			Method: "judged", Path: "src/api/a.ts", Fingerprint: "fp", InputDigest: "in", Reason: "why"}, time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestSessionAnswerContinueWritesTheGrant(t *testing.T) {
	isolateHome(t)
	rec := openDemoAsk(t, "sess-answer")
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "answer", "--session", "sess-answer", rec.ID, "continue"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), rec.ID+" answered continue") {
		t.Fatalf("out = %q", out.String())
	}
	s, _ := constraints.Load(goalScopeOf(t, "sess-answer"))
	if id, _ := constraints.FindAskGrant(s, "r", "v", "in", "src/api/a.ts", "fp"); id == "" {
		t.Fatalf("no grant: %+v", s.Asks)
	}
}

func TestSessionAnswerStopAndKeepAsking(t *testing.T) {
	isolateHome(t)
	rec := openDemoAsk(t, "sess-answer-2")
	a, _, errb := testApp(nil)
	if code := a.run([]string{"session", "answer", rec.ID, "keep-asking", "--session", "sess-answer-2"}); code != exitOK {
		t.Fatalf("keep-asking exit %d: %s", code, errb.String())
	}
	if code := a.run([]string{"session", "answer", rec.ID, "stop", "--session", "sess-answer-2"}); code != exitOK {
		t.Fatalf("stop exit %d: %s", code, errb.String())
	}
	s, _ := constraints.Load(goalScopeOf(t, "sess-answer-2"))
	// keep-asking lifts the rule's standing questions, even one answered stop.
	if _, standing := constraints.AskedAbout(s, "r", "v", "fp"); s.Asks.Records[0].Answer != constraints.AskStop || standing {
		t.Fatalf("state = %+v", s.Asks)
	}
}

func TestSessionAnswerRefusesBadArguments(t *testing.T) {
	isolateHome(t)
	openDemoAsk(t, "sess-answer-3")
	for _, args := range [][]string{
		{"session", "answer", "--session", "sess-answer-3", "Q-1"},
		{"session", "answer", "--session", "sess-answer-3", "Q-1", "maybe"},
		{"session", "answer", "--session", "sess-answer-3", "C-1", "continue"},
		{"session", "answer", "--session", "sess-answer-3", "Q-7", "continue"},
	} {
		a, _, _ := testApp(nil)
		if code := a.run(args); code == exitOK {
			t.Errorf("%v succeeded", args)
		}
	}
}

// The desktop app appends --json to every command it runs: the answer then
// ends with one result event, and the human line goes to stderr.
func TestSessionAnswerJSONEndsWithOneResult(t *testing.T) {
	isolateHome(t)
	rec := openDemoAsk(t, "sess-answer-json")
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "answer", "--json", "--session", "sess-answer-json", rec.ID, "continue"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	docs := requireMachineLines(t, out.String())
	last := docs[len(docs)-1]
	if last["event"] != "result" || last["ok"] != true || last["id"] != rec.ID || last["answer"] != "continue" {
		t.Fatalf("result = %v", last)
	}
	if !strings.Contains(errb.String(), rec.ID+" answered continue") {
		t.Fatalf("stderr = %q", errb.String())
	}
}
