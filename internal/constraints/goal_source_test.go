package constraints

import (
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"testing"
)

func TestGoalSourceTracksWhoSetTheGoal(t *testing.T) {
	var s State
	applyOp(&s, lms.ExtractResult{Op: lms.GoalReplace, Goal: "update login"})
	if s.EffectiveGoal().Source != SourceExtracted {
		t.Fatalf("model goal: %+v", s.Extracted.Goal)
	}
	SetGoal(&s, "inspect the API")
	applyOp(&s, lms.ExtractResult{Op: lms.GoalPreserve})
	if s.EffectiveGoal().Source != SourceCLI {
		t.Fatalf("preserve changed manual source: %+v", s.Extracted.Goal)
	}
	applyOp(&s, lms.ExtractResult{Op: lms.GoalRefine, AreaPaths: []string{"src/api/**"}})
	if g := s.EffectiveGoal(); g.Source != SourceCLI || g.Text != "inspect the API" || len(g.AreaPaths) != 1 {
		t.Fatalf("a refine without new words changed who stated the goal: %+v", g)
	}
	applyOp(&s, lms.ExtractResult{Op: lms.GoalRefine, Goal: "inspect the login API"})
	if g := s.EffectiveGoal(); g.Source != SourceExtracted || g.Text != "inspect the login API" || s.Accepted.Goal.Text != "" {
		t.Fatalf("a prompt that restates the goal did not take over: %+v", s)
	}
}
