package constraints

import (
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

var askNow = time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)

func openTestAsk(s *State) AskRecord {
	return OpenAsk(s, AskRecord{
		RuleUID: "rule-1", RuleRevisionUID: "rev-1", Label: "new-api-endpoints-need-input-validation",
		Method: "judged", Path: "src/api/users.ts", Fingerprint: "fp-1", InputDigest: "in-1",
		Reason: "This edit may add an endpoint without input validation.",
	}, askNow)
}

func TestAskIDsAreSequentialAndNeverReused(t *testing.T) {
	var s State
	a, b := openTestAsk(&s), openTestAsk(&s)
	if a.ID != "Q-1" || b.ID != "Q-2" {
		t.Fatalf("ids = %s %s", a.ID, b.ID)
	}
	s.Asks.Records = s.Asks.Records[1:] // an old record pruned
	if c := openTestAsk(&s); c.ID != "Q-3" {
		t.Fatalf("an id was reused: %s", c.ID)
	}
}

// A continue answer is the grant for that exact call for the rest of the
// session: it is never spent, and another input or revision never takes it.
func TestAskAnswerContinueHoldsForTheExactCall(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	var s State
	a := openTestAsk(&s)
	if _, err := AnswerAsk(&s, a.ID, AskContinue, askNow); err != nil {
		t.Fatal(err)
	}
	granted := func(input, rev string) bool {
		id, _ := FindAskGrant(s, "rule-1", rev, input, "src/api/users.ts", "fp-1")
		return id != ""
	}
	if granted("in-2", "rev-1") {
		t.Fatal("a grant for one input resolved another")
	}
	if granted("in-1", "rev-2") {
		t.Fatal("a grant for one revision resolved another")
	}
	var attempt ToolAttempt
	for i := 0; i < 3; i++ {
		if !granted("in-1", "rev-1") {
			t.Fatalf("use %d: continue must keep letting the same call through", i+1)
		}
		if !ReserveAskGrant(&s, "call", &attempt, a.ID) {
			t.Fatalf("use %d: the grant could not be held", i+1)
		}
		if _, pending := FindAskGrant(s, "rule-1", "rev-1", "in-1", "src/api/users.ts", "fp-1"); !pending {
			t.Fatal("a held grant is not reported pending")
		}
		SettleAskReservation(&s, "call", "fp-1")
	}
}

func TestAskAnswerStopKeepsItDeniedAndRecords(t *testing.T) {
	var s State
	a := openTestAsk(&s)
	got, err := AnswerAsk(&s, a.ID, AskStop, askNow)
	if err != nil || got.Answer != AskStop || got.AnsweredAt.IsZero() {
		t.Fatalf("stop = %+v %v", got, err)
	}
	if id, _ := FindAskGrant(s, "rule-1", "rev-1", "in-1", "src/api/users.ts", "fp-1"); id != "" {
		t.Fatal("stop must not grant")
	}
	if _, err := AnswerAsk(&s, a.ID, AskContinue, askNow); err == nil {
		t.Fatal("an answered ask must not be answered again")
	}
}

// A question stands for its exact call while it is open or answered stop;
// another call, a continue answer and keep-asking leave none standing.
func TestAskStandsForItsExactCall(t *testing.T) {
	var s State
	a := openTestAsk(&s)
	if q, ok := AskedAbout(s, "rule-1", "rev-1", "fp-1"); !ok || q.ID != a.ID {
		t.Fatal("an open ask must stand for its call")
	}
	if _, ok := AskedAbout(s, "rule-1", "rev-1", "fp-2"); ok {
		t.Fatal("an ask stood for a different call")
	}
	if _, err := AnswerAsk(&s, a.ID, AskStop, askNow); err != nil {
		t.Fatal(err)
	}
	if q, ok := AskedAbout(s, "rule-1", "rev-1", "fp-1"); !ok || q.Answer != AskStop {
		t.Fatal("a stop answer must keep standing for its call")
	}
	b := openTestAsk(&s)
	if _, err := AnswerAsk(&s, b.ID, AskKeepAsking, askNow); err != nil {
		t.Fatal(err)
	}
	if _, ok := AskedAbout(s, "rule-1", "rev-1", "fp-1"); ok {
		t.Fatal("keep-asking must lift the rule's standing questions")
	}
	if id, _ := FindAskGrant(s, "rule-1", "rev-1", "in-1", "src/api/users.ts", "fp-1"); id != "" {
		t.Fatal("keep-asking alone does not let the call through")
	}
}

func TestAskAnswerRefusesUnknownIDsAndAnswers(t *testing.T) {
	var s State
	openTestAsk(&s)
	if _, err := AnswerAsk(&s, "Q-9", AskContinue, askNow); err == nil {
		t.Fatal("unknown id accepted")
	}
	if _, err := AnswerAsk(&s, "Q-1", "maybe", askNow); err == nil {
		t.Fatal("unknown answer accepted")
	}
}

func TestAskRecordsAreBounded(t *testing.T) {
	var s State
	for i := 0; i < MaxAskRecords+10; i++ {
		openTestAsk(&s)
	}
	if len(s.Asks.Records) != MaxAskRecords {
		t.Fatalf("records = %d", len(s.Asks.Records))
	}
}
