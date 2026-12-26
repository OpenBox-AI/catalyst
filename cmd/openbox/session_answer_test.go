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

// A second answer to a question already answered (in the agent's chat, another window or the
// terminal) is the already_resolved error, with the answer it has and when and where it was given,
// and changes nothing.
func TestSessionAnswerAlreadyResolvedIsItsOwnError(t *testing.T) {
	isolateHome(t)
	rec := openDemoAsk(t, "sess-answer-done")
	if _, err := constraints.Update(goalScopeOf(t, "sess-answer-done"), func(s *constraints.State) error {
		_, err := constraints.AnswerAskVia(s, rec.ID, constraints.AskStop, constraints.AnsweredInChat, time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	a, out, _ := testApp(nil)
	if code := a.run([]string{"session", "answer", "--json", "--session", "sess-answer-done", rec.ID, "continue"}); code == exitOK {
		t.Fatal("a second answer succeeded")
	}
	docs := requireMachineLines(t, out.String())
	last := docs[len(docs)-1]
	if last["event"] != "error" || last["code"] != "already_resolved" || last["id"] != rec.ID || last["answer"] != constraints.AskStop ||
		last["answered_at"] != "2026-12-18T09:30:00Z" || last["answered_via"] != constraints.AnsweredInChat {
		t.Fatalf("error = %v", last)
	}
	s, _ := constraints.Load(goalScopeOf(t, "sess-answer-done"))
	if s.Asks.Records[0].Answer != constraints.AskStop {
		t.Fatalf("the first answer changed: %+v", s.Asks.Records[0])
	}
}

// An answer from the app is recorded as given in the app, so a later answer elsewhere can say so.
func TestSessionAnswerRecordsWhereItWasGiven(t *testing.T) {
	isolateHome(t)
	rec := openDemoAsk(t, "sess-answer-via")
	a, _, errb := testApp(nil)
	if code := a.run([]string{"session", "answer", "--session", "sess-answer-via", rec.ID, "stop"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	s, _ := constraints.Load(goalScopeOf(t, "sess-answer-via"))
	if s.Asks.Records[0].AnsweredVia != constraints.AnsweredInApp {
		t.Fatalf("answered_via = %q", s.Asks.Records[0].AnsweredVia)
	}
}
