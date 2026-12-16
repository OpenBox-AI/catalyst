// Package constraintstest builds persisted session history for upgrade tests.
package constraintstest

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// PendingGoalQuestion persists a question with the identity and scope used by
// the previous goal gate. The provider can answer it after upgrading.
func PendingGoalQuestion(t *testing.T, scope constraints.Scope, root, tool string, input any, path string) {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	attempt := constraints.NewAttempt(tool, raw, root, "")
	changes := constraints.Normalise(tool, raw, root, nil)
	key := constraints.CallActionKey(tool, changes, attempt)
	_, err = constraints.Update(scope, func(s *constraints.State) error {
		result := constraints.DriftResult{Tool: tool, Active: true, ActionKey: key, GoalRevision: s.EffectiveGoal().Revision, Segment: s.Drift.Segment, DecisionRevision: s.Drift.DecisionRevision,
			Signals: []constraints.DriftSignal{{Kind: constraints.SignalGoalJudge, Path: path}}, Files: []string{path}}
		if constraints.CommitDrift(s, result, true, "Does this change serve the session goal?", time.Now().UTC()) == nil {
			t.Fatal("could not persist historical question")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
