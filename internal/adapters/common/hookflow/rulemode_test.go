package hookflow

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// Every on_violation a rule may hold has its own entry in ruleModes, and
// none maps to none: a break always does something. A value added to
// decide.ViolationActions without an entry fails here.
func TestRuleModeCoversEveryOnViolation(t *testing.T) {
	for _, v := range decide.ViolationActions {
		m, ok := ruleModes[v]
		if !ok {
			t.Errorf("on_violation %q has no entry in ruleModes", v)
			continue
		}
		if m == check.ActNone {
			t.Errorf("on_violation %q: a break does nothing", v)
		}
		if check.Act(m, check.GradeProven, check.OnUnknownAskOnce, false) != m {
			t.Errorf("on_violation %q: mode %q is not one check.Act keeps on proven evidence", v, m)
		}
	}
	if got := ruleMode("not-a-value"); got != check.ActAsk {
		t.Errorf("an action outside ruleModes: %q, want ask", got)
	}
}

// A warn rule's exact break lets the call go on, as an allow does, and is
// never named as a break that stops the call; every stricter action still
// stops it.
func TestBreakDecisionWarnGoesOn(t *testing.T) {
	want := map[string]string{
		decide.ActionWarn:        perCallAllow,
		decide.ActionAcknowledge: perCallRequireApproval,
		decide.ActionApprove:     perCallRequireApproval,
		decide.ActionBlock:       perCallBlock,
	}
	for _, v := range decide.ViolationActions {
		if got := breakDecision(v); got != want[v] {
			t.Errorf("breakDecision(%q) = %q, want %q", v, got, want[v])
		}
	}
	if got := ruleMode(decide.ActionWarn); got != check.ActNote {
		t.Errorf("ruleMode(warn) = %q, want a note", got)
	}
}
