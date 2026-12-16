package constraints

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// The first prompt is tied to a goal only when the extraction that made the
// goal read it. A first prompt that yielded no goal is not the source of the
// goal a later prompt produced: sending it as that goal's first message would
// show the judge a request that never led to the goal.
func TestFirstMessageIsNotTiedToAGoalALaterPromptProduced(t *testing.T) {
	isolate(t)
	const sid = "sess-first-goal-late"
	rev := mustQueue(t, sid, "hey, can you look around?")
	if !ApplyExtraction(sc(sid), rev, lms.ExtractResult{Revision: rev, Op: lms.GoalPreserve}) {
		t.Fatal("the first extraction, which found no goal, was not applied")
	}
	s, _ := Load(sc(sid))
	if s.Extracted.Goal.Text != "" {
		t.Fatalf("the first prompt produced a goal: %q", s.Extracted.Goal.Text)
	}
	rev = mustQueue(t, sid, "Fix the login page")
	if !ApplyExtraction(sc(sid), rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "Fix the login page"}) {
		t.Fatal("the second extraction was not applied")
	}
	s, _ = Load(sc(sid))
	if s.Extracted.Goal.Text != "Fix the login page" {
		t.Fatalf("goal = %q", s.Extracted.Goal.Text)
	}
	if got := s.FirstMessageForGoal(); got != "" {
		t.Fatalf("the first prompt is sent as the source of a goal it did not produce: %q", got)
	}
	if s.FirstGoal != "" {
		t.Fatalf("FirstGoal was bound to a later extraction: %q", s.FirstGoal)
	}
}

// An extraction that read the first prompt together with later ones (the
// first extraction had not applied yet) still ties it.
func TestFirstMessageIsTiedWhenOneExtractionReadsTheFirstPromptAmongOthers(t *testing.T) {
	isolate(t)
	const sid = "sess-first-goal-batched"
	mustQueue(t, sid, "Fix the login page.")
	rev := mustQueue(t, sid, "and tidy billing")
	if !ApplyExtraction(sc(sid), rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "Fix the login page and tidy billing"}) {
		t.Fatal("the batched extraction was not applied")
	}
	s, _ := Load(sc(sid))
	if got := s.FirstMessageForGoal(); got != "Fix the login page." {
		t.Fatalf("the first message = %q", got)
	}
}
