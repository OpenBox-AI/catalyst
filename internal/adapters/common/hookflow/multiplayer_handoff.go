package hookflow

import (
	"context"
	"errors"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// HandoffResult is what a handoff changed in the session it went to.
type HandoffResult struct {
	From, To constraints.Scope
	// Goal is the goal handed over; GoalSet reports that it became the
	// session's goal, and KeptGoal is the goal the developer had set on the
	// session, which a handoff never replaces.
	Goal     string `json:"goal,omitempty"`
	GoalSet  bool   `json:"goal_set"`
	KeptGoal string `json:"kept_goal,omitempty"`
	// Added are the restrictions added; Already counts those the session
	// already held.
	Added    []constraints.Constraint `json:"added"`
	Already  int                      `json:"already"`
	Revision int                      `json:"-"`
}

// ErrNothingToHandOff is a handoff from a session with no goal and no
// standing restrictions.
var ErrNothingToHandOff = errors.New("that session has no goal or restrictions to hand off")

// ApplyHandoff copies from's goal and standing restrictions into to's goal
// memory, as the developer's own: the goal becomes to's goal unless the
// developer set one there (it is never replaced), and each restriction to
// does not already hold is added as an accepted constraint. The caller
// compiles the added constraints' checks.
func ApplyHandoff(from, to constraints.Scope) (HandoffResult, error) {
	res := HandoffResult{From: from, To: to}
	if from.Key() == to.Key() {
		return res, errors.New("a session cannot hand off to itself")
	}
	src, err := constraints.Load(from)
	if err != nil {
		return res, err
	}
	in := IntentOf(src)
	if in.Goal == "" && len(in.Restrictions) == 0 {
		return res, ErrNothingToHandOff
	}
	res.Goal = in.Goal
	_, err = constraints.Update(to, func(s *constraints.State) error {
		res.Added, res.Already, res.GoalSet, res.KeptGoal = nil, 0, false, ""
		if in.Goal != "" {
			if g := s.EffectiveGoal(); g.Text != "" && g.Status != constraints.GoalReleased && g.Source != constraints.SourceExtracted {
				res.KeptGoal = g.Text
			} else {
				constraints.SetGoal(s, in.Goal)
				res.GoalSet = true
			}
		}
		held := map[string]bool{}
		for _, c := range s.AllConstraints() {
			if !c.Released {
				held[c.Text] = true
			}
		}
		for _, r := range in.Restrictions {
			if held[r] {
				res.Already++
				continue
			}
			held[r] = true
			s.Accepted.Goal.Revision = s.MemoryRevision() + 1
			res.Added = append(res.Added, constraints.AddConstraint(s, r, constraints.SourceCLI))
		}
		if res.GoalSet || len(res.Added) > 0 {
			s.InjectionPending = true // the session's next prompt re-tells it
		}
		constraints.TransferOpenObligations(s, src)
		// A repeated handoff also needs a new measurement. Failure leaves
		// obligations open and cannot inherit the source's verification.
		if err := refreshHandoff(context.Background(), s, to.RuleDecisionsOnly, true); err != nil {
			s.FollowThrough.Pending = "unverified"
			s.FollowThrough.Grant = nil
		}
		res.Revision = s.PromptRevision
		return nil
	})
	return res, err
}
