package main

import (
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestSessionDriftView(t *testing.T) {
	isolateHome(t)
	at := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)
	s := constraints.State{SessionID: "view", ProjectRoot: "/work/repo"}
	constraints.SetGoal(&s, "edit the login page")
	revision := s.EffectiveGoal().Revision
	s.Drift.PendingQuestions = []constraints.DriftPending{
		{ID: "D-123456789ABCDEF0", At: at, Question: "Include billing?", Result: constraints.DriftResult{
			GoalRevision: revision, ActionKey: "invoice-write", Signals: []constraints.DriftSignal{{Path: "billing/invoice.go"}},
		}},
	}
	s.Drift.Receipts = []constraints.DriftReceipt{{At: at, QuestionID: "D-0000000000000001", Form: constraints.DriftAckOnce}}
	r := sessionRef{tool: "claude-code", state: s}
	got := viewOf(r).Drift
	if waiting, _ := sessionDecisions(r); got == nil || len(got.Questions) != 1 || got.Questions[0].ID != s.Drift.PendingQuestions[0].ID ||
		len(got.Resolutions) != 1 || got.Resolutions[0].Outcome != constraints.DriftApplied || len(waiting) != 1 {
		t.Fatalf("structured drift view: %+v", got)
	}
	r.state.SealedAt = at
	if waiting, _ := sessionDecisions(r); len(viewOf(r).Drift.Questions) != 0 || len(viewOf(r).Drift.Resolutions) != 1 || len(waiting) != 0 {
		t.Fatalf("sealed session drift view: %+v", viewOf(r).Drift)
	}
}

// `session show` prints the judged evidence, the interruption count
// against the cap, the open drift question and why drift is off.
func TestSessionShowDriftAndJudgedLines(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-drift-show")
	if _, err := constraints.Update(goalScopeOf(t, "sess-drift-show"), func(s *constraints.State) error {
		s.Judged = &constraints.JudgedState{Verdict: constraints.VerdictAdvise, Evidence: "component-reuse-m3plus-27.0.json"}
		s.Interruptions = constraints.Interruptions{Total: 3, Judged: 2, ByCause: map[string]int{constraints.CauseDrift: 1, constraints.CauseJudged: 2}}
		s.Drift.PendingQuestion = &constraints.DriftPending{Question: "Is src/api part of the login work?"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "show"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	for _, want := range []string{
		"judged: advise (evidence component-reuse-m3plus-27.0.json)\n",
		"interruptions: 2/10 (judged; 3 question(s) in all: constraint 0, drift 1, judged 2)\n",
		"drift question: Is src/api part of the login work?\n",
		"drift: active (0 authored rules)\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("show missing %q:\n%s", want, out.String())
		}
	}
	if _, err := constraints.Update(goalScopeOf(t, "sess-drift-show"), func(s *constraints.State) error {
		s.Judged.Verdict = constraints.VerdictDeterministicOnly
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	a, out, _ = testApp(nil)
	a.run([]string{"session", "show"})
	if !strings.Contains(out.String(), "judged: deterministic-only (evidence component-reuse-m3plus-27.0.json; the judge is not run)") {
		t.Errorf("deterministic-only not shown:\n%s", out.String())
	}
}
