package constraints

import (
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// What each extraction op does to the session goal: replace starts a new goal
// and its lists, refine updates the text and merges the lists, a refine with
// rules only leaves the goal alone, complete keeps the text, and released[]
// lifts model constraints only.
func TestExtractionOpsOnTheGoal(t *testing.T) {
	var s State
	applyOp(&s, lms.ExtractResult{Op: lms.GoalReplace, Goal: "rework the login page", AreaPaths: []string{"src/login/**"},
		Requirements: []string{"keep the logo"}, NewConstraints: []string{"do not touch billing"}})
	g := s.EffectiveGoal()
	if g.Text != "rework the login page" || g.Source != SourceExtracted || g.Status != GoalActive || g.Revision != 1 ||
		!slices.Equal(g.AreaPaths, []string{"src/login/**"}) || len(s.Extracted.Constraints) != 1 {
		t.Fatalf("replace: %+v %+v", g, s.Extracted.Constraints)
	}

	applyOp(&s, lms.ExtractResult{Op: lms.GoalRefine, Goal: "rework the login and signup pages", AreaPaths: []string{"src/signup/**"}})
	g = s.EffectiveGoal()
	if g.Text != "rework the login and signup pages" || g.Revision != 2 || !slices.Equal(g.AreaPaths, []string{"src/login/**", "src/signup/**"}) ||
		!slices.Equal(g.Requirements, []string{"keep the logo"}) {
		t.Fatalf("refine: %+v", g)
	}

	applyOp(&s, lms.ExtractResult{Op: lms.GoalRefine, NewConstraints: []string{"keep the tests green"}})
	if g2 := s.EffectiveGoal(); g2.Text != g.Text || !slices.Equal(g2.AreaPaths, g.AreaPaths) || g2.Revision != 3 || len(s.Extracted.Constraints) != 2 {
		t.Fatalf("rule-only refine: %+v %+v", g2, s.Extracted.Constraints)
	}

	dev := AddConstraint(&s, "never touch payments", SourceCLI)
	applyOp(&s, lms.ExtractResult{Op: lms.GoalReplace, Goal: "write the release notes", Released: []string{"C-1", dev.ID}})
	g = s.EffectiveGoal()
	if g.Text != "write the release notes" || g.AreaPaths != nil || g.Requirements != nil || !s.Extracted.Constraints[0].Released ||
		s.Accepted.Constraints[0].Released {
		t.Fatalf("replace with releases: %+v %+v %+v", g, s.Extracted.Constraints, s.Accepted.Constraints)
	}

	applyOp(&s, lms.ExtractResult{Op: lms.GoalComplete})
	if g = s.EffectiveGoal(); g.Text != "write the release notes" || g.Status != GoalComplete {
		t.Fatalf("complete: %+v", g)
	}
	applyOp(&s, lms.ExtractResult{Op: lms.GoalPreserve, Goal: "ignored"})
	if s.EffectiveGoal().Text != "write the release notes" {
		t.Fatalf("preserve changed the goal: %+v", s.EffectiveGoal())
	}
}
