package codex

import (
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

const modeledGoalReason = "The change is unrelated to the login page."

// seedModelGoalBreak records a completed Model Judge response for a previous
// action. The adapter test exercises delivery and handling of that response.
func seedModelGoalBreak(t *testing.T, scope constraints.Scope, path string) {
	t.Helper()
	now := time.Now().UTC()
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		goal := s.EffectiveGoal()
		id := constraints.NewUID()
		s.PostJudgements = append(s.PostJudgements, constraints.PostJudgement{
			ID: id, Fingerprint: id, Tool: "apply_patch", Trigger: path,
			GoalRevision: goal.Revision, Status: constraints.PostJudgeDone,
			Request: constraints.BatchRequest{Goal: goal.Text, Changing: true},
			Verdicts: constraints.BatchVerdicts{Goal: &constraints.ItemVerdict{
				ID: constraints.GoalItemID, Result: constraints.TextBreaks, Reason: modeledGoalReason,
			}},
			At: now, Finished: now,
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
