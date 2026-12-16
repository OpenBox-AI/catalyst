package hookflow

import (
	"context"
	"errors"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

type ruleOpportunity struct {
	rule        constraints.ActiveRule
	owner, mode string
}

// No state write or model call is needed for a repeated opportunity.
func recordRuleOpportunities(ctx context.Context, scope constraints.Scope, before constraints.State, rules []ruleOpportunity) error {
	if len(rules) == 0 || scope.SessionID == "" {
		return nil
	}
	seen := make(map[string]bool, len(before.FollowThrough.Items))
	for _, o := range before.FollowThrough.Items {
		seen[o.Ref] = true
	}
	all := true
	for _, r := range rules {
		if !seen[constraints.ObligationRef(before, r.rule, r.owner, r.mode)] {
			all = false
			break
		}
	}
	if all {
		return nil
	}
	_, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		if s.Recovery != nil || !s.SealedAt.IsZero() || !s.Run.StartedAt.Equal(before.Run.StartedAt) || s.Drift.Segment != before.Drift.Segment {
			return errors.New("session changed before rule observation")
		}
		for _, r := range rules {
			constraints.TrackObligation(s, r.rule, r.owner, r.mode)
		}
		return nil
	})
	return err
}
