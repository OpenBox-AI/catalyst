package constraints

import (
	"encoding/json"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// Memory is one authority's view of the task. Constraint IDs are unique
// across both memories, including after a developer accepts a check.
type Memory struct {
	Goal        Goal         `json:"goal,omitzero"`
	Constraints []Constraint `json:"constraints,omitempty"`
}

// EffectiveGoal is the session goal: the latest statement of intent, from a
// prompt or from the developer (Source says which). Accepted.Goal holds no
// goal, only the revision counter of the developer's own constraint edits.
func (s State) EffectiveGoal() Goal { return s.Extracted.Goal }

// GoalOrigin names who stated the goal, as OpenBox shows it beside the
// goal's text.
func GoalOrigin(g Goal) string {
	if g.Source == SourceExtracted {
		return "from your prompts"
	}
	return "set by you"
}

func (s State) MemoryRevision() int {
	return max(s.Accepted.Goal.Revision, s.Extracted.Goal.Revision)
}

// AllConstraints returns accepted rules first, including released history.
func (s State) AllConstraints() []Constraint {
	return slices.Concat(s.Accepted.Constraints, s.Extracted.Constraints)
}

func (s *State) constraint(id string) (*Memory, int) {
	for _, m := range []*Memory{&s.Accepted, &s.Extracted} {
		for i := range m.Constraints {
			if m.Constraints[i].ID == id {
				return m, i
			}
		}
	}
	return nil, -1
}

func (m Memory) modelContext() *lms.CurrentGoal {
	g := &lms.CurrentGoal{}
	if m.Goal.Status != GoalReleased {
		g.Text = m.Goal.Text
	}
	for _, c := range m.Constraints {
		if !c.Released {
			g.Constraints = append(g.Constraints, lms.ConstraintRef{ID: c.ID, Text: c.Text})
		}
	}
	if g.Text == "" && len(g.Constraints) == 0 {
		return nil
	}
	return g
}

// Older session files stored a single goal and rule list. Preserve their IDs,
// checks, releases and revisions. Unknown origins keep their blocking authority.
// Files from when a goal could be accepted keep that goal as the session goal
// (its text, source and revision); the extracted goal it outranked is dropped,
// the revision counter never moves back, and the replaced-goal marker those
// files carried (drift.previous_goal) is no longer a field, so it is ignored.
// An open question about a goal change (the goal_changed signal, which no
// longer exists) is dropped: it asked for a confirmation there is no way to
// give.
func (s *State) UnmarshalJSON(data []byte) error {
	type fields State
	var decoded struct {
		fields
		Goal        *Goal        `json:"goal"`
		Constraints []Constraint `json:"constraints"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*s = State(decoded.fields)
	if g := decoded.Goal; g != nil {
		s.Extracted.Goal = *g
	}
	if g := s.Accepted.Goal; g.Text != "" {
		s.Accepted.Goal = Goal{Revision: max(g.Revision, s.Extracted.Goal.Revision)}
		s.Extracted.Goal = g
	}
	for _, c := range decoded.Constraints {
		if c.Source == SourceExtracted && (c.Check == nil || c.Check.Status != CheckConfirmed) {
			s.Extracted.Constraints = append(s.Extracted.Constraints, c)
		} else {
			s.Accepted.Constraints = append(s.Accepted.Constraints, c)
		}
	}
	goalChanged := func(q DriftPending) bool {
		return slices.ContainsFunc(q.Result.Signals, func(sg DriftSignal) bool { return sg.Kind == removedGoalChanged })
	}
	if q := s.Drift.PendingQuestion; q != nil && goalChanged(*q) {
		s.Drift.PendingQuestion = nil
	}
	s.Drift.PendingQuestions = slices.DeleteFunc(s.Drift.PendingQuestions, goalChanged)
	if len(s.Drift.PendingQuestions) == 0 {
		s.Drift.PendingQuestions = nil
	}
	return nil
}

// removedGoalChanged is the drift signal an older version raised when a
// prompt replaced a goal that had not been confirmed.
const removedGoalChanged = "goal_changed"
