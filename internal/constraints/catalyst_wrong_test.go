package constraints

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

var wrongHeld = []CatalystHeldCheck{{Check: "repo", Rule: "R-7"}, {Check: "goal", Rule: "judge"}}

func askHeld(t *testing.T, s *State, action string, now time.Time) CatalystQuestion {
	t.Helper()
	q, ok := AskCatalyst(s, CatalystQuestion{Action: action, Basis: "b", Findings: "findings", Tool: "Bash", Held: wrongHeld,
		Summary: "Catalyst held a Bash action."}, now)
	if !ok || !reflect.DeepEqual(q.Held, wrongHeld) {
		t.Fatalf("ask %s = %+v, %v", action, q, ok)
	}
	return q
}

// A "Wrong" label leaves the question open and the receipts untouched: the
// developer still answers it, and the label releases nothing.
func TestCatalystWrongIsALabelNotAnAnswer(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	q := askHeld(t, &s, "a", now)
	res := LabelCatalystWrong(&s, s.SessionID, q.Sequence, "e1", now)
	if res.Status != CatalystApplied || !res.Open || res.Label != q.Label() || res.Tool != "Bash" || !reflect.DeepEqual(res.Held, wrongHeld) ||
		len(res.Wrong.IDs) != len(wrongHeld) || res.Wrong.QuestionID != q.ID || res.Wrong.Sequence != q.Sequence {
		t.Fatalf("label = %+v", res)
	}
	if open := OpenCatalystQuestions(s); len(open) != 1 || open[0].ID != q.ID {
		t.Fatalf("the label consumed the question: %+v", open)
	}
	if len(s.CatalystChat.Receipts) != 0 || HasCatalystRelease(s, "a", "b", "findings", "", false, now) || CatalystDeclined(s, "a") {
		t.Fatalf("the label was recorded as an answer: %+v", s.CatalystChat.Receipts)
	}
	// The answer still works after the label, and is the only receipt.
	if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Explicit: true, Form: CatalystOnce, EventID: "e2"}, now); r.Status != CatalystApplied {
		t.Fatalf("answer after the label = %+v", r)
	}
	if len(s.CatalystChat.Receipts) != 1 || !HasCatalystRelease(s, "a", "b", "findings", "", false, now) {
		t.Fatalf("receipts = %+v", s.CatalystChat.Receipts)
	}
	// Repeated, or redelivered, it is recorded once.
	for _, event := range []string{"e1", "e3"} {
		if again := LabelCatalystWrong(&s, s.SessionID, q.Sequence, event, now); again.Status != CatalystAlreadyApplied || again.Wrong.IDs[0] != res.Wrong.IDs[0] {
			t.Fatalf("repeat %s = %+v", event, again)
		}
	}
	if len(s.CatalystChat.Wrong) != 1 {
		t.Fatalf("labels = %+v", s.CatalystChat.Wrong)
	}
}

// Answered first, then labelled: the label finds the answered question by
// its number, and the answer stands.
func TestCatalystWrongAfterTheAnswer(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	q := askHeld(t, &s, "a", now)
	if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Explicit: true, Form: CatalystDecline, EventID: "e1"}, now); r.Status != CatalystApplied {
		t.Fatalf("answer = %+v", r)
	}
	before := append([]CatalystReceipt(nil), s.CatalystChat.Receipts...)
	res := LabelCatalystWrong(&s, s.SessionID, q.Sequence, "e2", now)
	if res.Status != CatalystApplied || res.Open || !reflect.DeepEqual(res.Held, wrongHeld) || res.Tool != "Bash" {
		t.Fatalf("label after the answer = %+v", res)
	}
	if !reflect.DeepEqual(before, s.CatalystChat.Receipts) || !CatalystDeclined(s, "a") {
		t.Fatalf("the label changed the answer: %+v", s.CatalystChat.Receipts)
	}
}

// An expired or unknown number, another session or a question from before
// the upgrade (no held checks) records nothing.
func TestCatalystWrongRecordsNothingWithoutAQuestion(t *testing.T) {
	now := time.Now()
	s := catalystChatState()
	q := askHeld(t, &s, "a", now)
	for name, tc := range map[string]struct {
		state    func() State
		session  string
		sequence uint64
		want     string
	}{
		"unknown number": {func() State { return s }, s.SessionID, q.Sequence + 40, CatalystStale},
		"goal changed": {func() State {
			c := s
			c.Extracted.Goal.Revision++
			return c
		}, s.SessionID, q.Sequence, CatalystStale},
		"answered under an earlier goal": {func() State {
			c := s
			c.CatalystChat.Questions = nil
			c.CatalystChat.Receipts = []CatalystReceipt{{QuestionID: q.ID, Sequence: q.Sequence, Held: wrongHeld, GoalRevision: q.GoalRevision - 1, Form: CatalystDecline}}
			return c
		}, s.SessionID, q.Sequence, CatalystStale},
		"no held checks": {func() State {
			c := s
			c.CatalystChat.Questions = []CatalystQuestion{q}
			c.CatalystChat.Questions[0].Held = nil
			return c
		}, s.SessionID, q.Sequence, CatalystStale},
		"another session": {func() State { return s }, "other", q.Sequence, CatalystInvalid},
		"number zero":     {func() State { return s }, s.SessionID, 0, CatalystInvalid},
	} {
		st := tc.state()
		st.CatalystChat.Wrong = nil
		if res := LabelCatalystWrong(&st, tc.session, tc.sequence, "e", now); res.Status != tc.want || len(st.CatalystChat.Wrong) != 0 {
			t.Errorf("%s: %+v, labels %+v", name, res, st.CatalystChat.Wrong)
		}
	}
}

func TestCatalystWrongLabelsAreBounded(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	for i := range maxCatalystWrong + 5 {
		q := askHeld(t, &s, "act-"+string(rune('a'+i)), now)
		if res := LabelCatalystWrong(&s, s.SessionID, q.Sequence, "", now); res.Status != CatalystApplied {
			t.Fatalf("label %d = %+v", i, res)
		}
	}
	if n := len(s.CatalystChat.Wrong); n != maxCatalystWrong {
		t.Fatalf("%d labels kept", n)
	}
}

// Held checks are cleaned, deduplicated and bounded when the question is
// asked, and the stored label keeps no reply text.
func TestCatalystHeldChecksAreCleaned(t *testing.T) {
	held := []CatalystHeldCheck{{Check: "repo", Rule: "R-1"}, {Check: "repo", Rule: "R-1"}, {Check: "", Rule: "x"}, {Check: "goal", Rule: "line\nbreak"}}
	for i := range maxCatalystHeld + 2 {
		held = append(held, CatalystHeldCheck{Check: "repo", Rule: "R-x" + string(rune('a'+i))})
	}
	got := cleanHeldChecks(held)
	if len(got) != maxCatalystHeld || got[0] != (CatalystHeldCheck{Check: "repo", Rule: "R-1"}) || got[1] != (CatalystHeldCheck{Check: "goal", Rule: "line break"}) {
		t.Fatalf("cleaned = %+v", got)
	}
	s := catalystChatState()
	q := askHeld(t, &s, "a", time.Now())
	LabelCatalystWrong(&s, s.SessionID, q.Sequence, "SENTINEL_EVENT", time.Now())
	raw, err := json.Marshal(s.CatalystChat.Wrong)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SENTINEL") || strings.Contains(strings.ToLower(string(raw)), "wrong") {
		t.Fatalf("the stored label keeps reply text: %s", raw)
	}
}

// The chat label's value is one no count reads: CheckLabelOf rejects it,
// ChatWrongLabelOf reads it, and it carries only the label record's keys.
func TestChatWrongLabelIsReadOnlyForItsOwnColumn(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	if LabelFor(AnswerCatalystWrong) != LabelChatWrong {
		t.Fatalf("LabelFor(%q) = %q", AnswerCatalystWrong, LabelFor(AnswerCatalystWrong))
	}
	s := catalystChatState()
	q := askHeld(t, &s, "a", time.Now())
	res := LabelCatalystWrong(&s, s.SessionID, q.Sequence, "e1", time.Now())
	EmitCatalystWrongLabels("claude-code", s.SessionID, res)
	recs, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == trace.StageCheckLabel })
	if err != nil || len(recs) != len(wrongHeld) {
		t.Fatalf("records = %+v, %v", recs, err)
	}
	for i, r := range recs {
		if _, ok := CheckLabelOf(r); ok {
			t.Fatalf("CheckLabelOf read a chat label: %+v", r)
		}
		l, ok := ChatWrongLabelOf(r)
		if !ok || l.Check != wrongHeld[i].Check || l.Rule != wrongHeld[i].Rule || l.Tool != "Bash" || l.OccurrenceID != res.Wrong.IDs[i] ||
			l.Label != LabelChatWrong || l.Provider != "claude-code" {
			t.Fatalf("chat label %d = %+v, %v", i, l, ok)
		}
		for k := range r.Detail {
			switch k {
			case labelKeyCheck, labelKeyRule, labelKeyTool, labelKeyAnswer, labelKeyLabel, labelKeyOccurrence:
			default:
				t.Fatalf("unexpected detail key %q in %+v", k, r.Detail)
			}
		}
	}
	// A false label is not a chat label.
	EmitCheckLabel(CheckLabel{Check: "repo", Rule: "R-7", Answer: DriftAckWrong, OccurrenceID: res.Wrong.IDs[0]})
	recs, _, _ = trace.Read(dir, func(r trace.Record) bool { return r.Stage == trace.StageCheckLabel })
	if _, ok := ChatWrongLabelOf(recs[len(recs)-1]); ok {
		t.Fatal("ChatWrongLabelOf read a false label")
	}
	if l, ok := CheckLabelOf(recs[len(recs)-1]); !ok || l.Label != LabelFalse {
		t.Fatalf("CheckLabelOf = %+v, %v", l, ok)
	}
}
