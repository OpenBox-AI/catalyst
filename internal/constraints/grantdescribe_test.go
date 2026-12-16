package constraints

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

func describeTestState() State {
	return State{SessionID: "s-1", Tool: "claude-code", AgentID: "main", ProjectRoot: "/work/app"}
}

func driftMessage(t *testing.T, s State, c DriftConfirmation) []byte {
	t.Helper()
	m, err := approvalsig.Message(c.kind(), c.fields(s))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// A lasting drift confirmation moves without a new confirmation only by
// its rebinding to a refined goal: a higher goal revision, nothing else.
func TestDriftConfirmationResealsOnlyToAHigherGoalRevision(t *testing.T) {
	s := describeTestState()
	c := DriftConfirmation{Scope: ScopeException, Kind: SignalOutsideArea, Dir: "src/api", GoalRevision: 3, Segment: 1,
		Reason: "r", At: time.Unix(5, 0).UTC()}
	prev := driftMessage(t, s, c)
	raised := c
	raised.GoalRevision = 4
	if err := approvalsig.CheckReseal(prev, driftMessage(t, s, raised)); err != nil {
		t.Fatalf("the rebinding was refused: %v", err)
	}
	for name, change := range map[string]func(*DriftConfirmation){
		"same revision":  func(c *DriftConfirmation) {},
		"lower revision": func(c *DriftConfirmation) { c.GoalRevision = 2 },
		"other segment":  func(c *DriftConfirmation) { c.GoalRevision, c.Segment = 4, 2 },
		"other dir":      func(c *DriftConfirmation) { c.GoalRevision, c.Dir = 4, "/" },
		"other kind":     func(c *DriftConfirmation) { c.GoalRevision, c.Kind = 4, "" },
		"task scope":     func(c *DriftConfirmation) { c.GoalRevision, c.Scope = 4, ScopeTask },
	} {
		next := c
		change(&next)
		if err := approvalsig.CheckReseal(prev, driftMessage(t, s, next)); !errors.Is(err, approvalsig.ErrResealRefused) {
			t.Errorf("%s: resealed (%v)", name, err)
		}
	}
	other := s
	other.SessionID = "s-2"
	raised.GoalRevision = 4
	if err := approvalsig.CheckReseal(prev, driftMessage(t, other, raised)); !errors.Is(err, approvalsig.ErrResealRefused) {
		t.Errorf("moved to another session: %v", err)
	}
}

// The other lasting kinds are never moved, so none of them is resealed.
func TestAcknowledgementRecordsAreNeverResealed(t *testing.T) {
	s := describeTestState()
	at := time.Unix(5, 0).UTC()
	for kind, fields := range map[string]any{
		sigLatch:       Latch{ConstraintUID: "c", Revision: 1, Reason: "r", At: at}.fields(s),
		sigSuppression: Suppression{ConstraintUID: "c", Revision: 1, Path: "a.go", Fingerprint: "fp", At: at}.fields(s),
		sigOverride:    Override{Attempt: "a", ConstraintUID: "c", At: at}.fields(s),
		sigAskAnswer:   AskRecord{ID: "Q-1", RuleUID: "r", Answer: AskContinue, AnsweredAt: at}.answerFields(s),
	} {
		m, _ := approvalsig.Message(kind, fields)
		if err := approvalsig.CheckReseal(m, m); !errors.Is(err, approvalsig.ErrResealRefused) {
			t.Errorf("%s was resealed: %v", kind, err)
		}
	}
}

// Each lasting record reads in a consent window from its own signed fields.
func TestLastingRecordsDescribeTheirSignedFields(t *testing.T) {
	s := describeTestState()
	at := time.Unix(5, 0).UTC()
	for _, tc := range []struct {
		kind   string
		fields any
		want   []string
	}{
		{sigLatch, Latch{ConstraintUID: "uid-latch", Revision: 7, Reason: "why", At: at}.fields(s), []string{`"uid-latch"`, "revision 7", `"s-1"`}},
		{sigSuppression, Suppression{ConstraintUID: "uid-sup", Revision: 2, CheckKind: "regex", Path: "a.go", Fingerprint: "fp-9", At: at}.fields(s),
			[]string{`"uid-sup"`, `"a.go"`, `"fp-9"`, `"regex"`}},
		{sigOverride, Override{Attempt: "att-1", ConstraintUID: "uid-ovr", At: at}.fields(s), []string{`"uid-ovr"`, `"att-1"`}},
		{sigDriftLasting, DriftConfirmation{Scope: ScopeTask, Kind: SignalOutsideArea, Dir: "src/api", GoalRevision: 3, At: at,
			Signals: []DriftSignal{{Kind: SignalDependencyManifest, Path: "go.mod"}}}.fields(s),
			[]string{`"task"`, `"src/api"`, "goal revision 3", `"go.mod"`, `"` + SignalDependencyManifest + `"`}},
		{sigAskAnswer, AskRecord{ID: "Q-4", RuleUID: "rule-x", RuleRevisionUID: "rev-2", Method: "path", Path: "b.go", Answer: AskContinue, AnsweredAt: at}.answerFields(s),
			[]string{`"Q-4"`, `"rule-x"`, `"rev-2"`, `"b.go"`}},
	} {
		m, err := approvalsig.Message(tc.kind, tc.fields)
		if err != nil {
			t.Fatal(err)
		}
		text, err := approvalsig.Describe(m)
		if err != nil {
			t.Fatalf("%s: %v", tc.kind, err)
		}
		for _, w := range tc.want {
			if !strings.Contains(text, w) {
				t.Errorf("%s: %q lacks %s", tc.kind, text, w)
			}
		}
	}
}
