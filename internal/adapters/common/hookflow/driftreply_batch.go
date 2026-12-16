package hookflow

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/usageanalytics"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

var batchApprovalStart = regexp.MustCompile(`(?i)^allow (?:these actions )?once for\s+`)
var batchApprovalEnd = regexp.MustCompile(`(?i)[:\s]+allow once[.!]?$`)
var batchIDList = regexp.MustCompile(`(?i)^D-[0-9A-F]{16}(?:(?:\s*,\s*(?:and\s+)?|\s+and\s+)D-[0-9A-F]{16})*[.!]?$`)

// Only explicit, unconditional decisions enter this path. The agent cannot
// turn a quoted phrase or a list containing unrelated prose into a grant.
func explicitDriftBatch(prompt string) (ids []string, matched, valid bool) {
	text := strings.TrimSpace(prompt)
	if batchApprovalStart.MatchString(text) {
		text, matched = batchApprovalStart.ReplaceAllString(text, ""), true
	} else if batchApprovalEnd.MatchString(text) && dialogReviewID.MatchString(text) {
		text, matched = batchApprovalEnd.ReplaceAllString(text, ""), true
	}
	if !matched || len(prompt) > 4096 || !batchIDList.MatchString(text) {
		return nil, matched, false
	}
	seen := map[string]bool{}
	for _, id := range dialogReviewID.FindAllString(text, -1) {
		id = strings.ToUpper(id)
		if seen[id] {
			return nil, true, false
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, true, len(ids) > 0 && len(ids) <= 16
}

func resolveDriftBatch(ctx context.Context, scope constraints.Scope, state constraints.State, eventID, prompt string, ids []string) string {
	var replies []constraints.DriftReply
	fingerprint := constraints.DriftReplyFingerprint(RedactText(decision.NewRedactor(), prompt))
	for _, id := range ids {
		digest := sha256.Sum256([]byte(eventID + "\x00" + id))
		replies = append(replies, constraints.DriftReply{
			SessionID: scope.SessionID, QuestionID: id, ExplicitID: true,
			GoalRevision: state.EffectiveGoal().Revision, Form: constraints.DriftAckOnce,
			Reason: "Allow once for these actions", EventID: fmt.Sprintf("batch:%x", digest), Fingerprint: fingerprint,
		})
	}
	results, err := applyDriftReplies(ctx, scope, replies)
	if err != nil {
		return "OpenBox could not record this batch. No new approvals were saved. " + err.Error()
	}
	var lines []string
	for _, result := range results {
		lines = append(lines, driftContinuation(result))
	}
	return strings.Join(lines, "\n")
}

// UpdateCtx writes only when its callback succeeds. A stale/conflicting item
// therefore rolls back every new decision in the submitted batch.
func applyDriftReplies(ctx context.Context, scope constraints.Scope, replies []constraints.DriftReply) ([]constraints.DriftResolution, error) {
	if len(replies) == 0 || len(replies) > 16 {
		return nil, errors.New("Present separate chat choices for the pending actions.")
	}
	var results []constraints.DriftResolution
	_, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		if s.CreatedAt.IsZero() || s.Recovery != nil {
			return errors.New("Session state is unavailable; the actions remain blocked.")
		}
		for _, reply := range replies {
			if err := ctx.Err(); err != nil {
				return err
			}
			if reply.Form == constraints.DriftAckTask && len(replies) > 1 {
				return errors.New("A task change needs its own decision.")
			}
			result := constraints.ResolveDrift(s, reply)
			if result.Status == constraints.DriftNeedsConfirmation {
				// A lasting answer in the batch: nothing in it is recorded,
				// and the caller hands the batch to the confirmation.
				return result.Err
			}
			if result.Status != constraints.DriftApplied && result.Status != constraints.DriftAlreadyApplied {
				return errors.New(driftContinuation(result))
			}
			results = append(results, result)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, result := range results {
		if result.Status == constraints.DriftApplied {
			usageanalytics.DecisionResolved()
		}
	}
	return results, nil
}
