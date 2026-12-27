package hookflow

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

const driftReplyBudget = 10 * time.Second

// interpretDriftReply asks the helper which of questions the reply answers
// and how.
func interpretDriftReply(ctx context.Context, client *lms.Client, state constraints.State, questions []constraints.DriftPending, prompt string) (lms.DriftReplyResult, error) {
	if client == nil {
		return lms.DriftReplyResult{}, errors.New("reply interpreter unavailable")
	}
	if reminderTag.MatchString(prompt) {
		// The model could take a note's text for the developer's answer.
		return lms.DriftReplyResult{}, errors.New("the reply holds a system reminder")
	}
	redactor := decision.NewRedactor()
	payload := lms.DriftReplyPayload{Goal: RedactText(redactor, state.EffectiveGoal().Text), Reply: prompt}
	for _, q := range questions {
		question := lms.DriftReplyQuestion{ID: q.ID, Question: RedactText(redactor, q.Question)}
		for _, file := range q.Result.Files {
			rel, err := filepath.Rel(state.ProjectRoot, file)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				question.Paths = append(question.Paths, RedactText(redactor, filepath.ToSlash(rel)))
			}
		}
		payload.Questions = append(payload.Questions, question)
	}
	// Keep time for the locked state transaction and final hook output.
	deadline := time.Now().Add(driftReplyBudget)
	if end, ok := ctx.Deadline(); ok && end.Add(-500*time.Millisecond).Before(deadline) {
		deadline = end.Add(-500 * time.Millisecond)
	}
	ictx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var answer lms.DriftReplyResult
	res, err := client.Do(ictx, constraints.LMSSession(state), lms.OpDriftReply, payload)
	if err != nil {
		return answer, err
	}
	// Validate at the caller boundary too, including recorded provider replays.
	op, err := lms.Prepare(lms.OpDriftReply, payload)
	if err != nil {
		return answer, err
	}
	normalized, err := op.Normalize(res)
	if err != nil {
		return answer, err
	}
	err = normalized.Decode(&answer)
	return answer, err
}

func driftContinuation(result constraints.DriftResolution) string {
	line := dialogReviewID.ReplaceAllString(result.Line, "this action")
	if result.Status == constraints.DriftAmbiguous {
		line = "OpenBox needs a choice for a specific action. Present the pending action choices in this chat; no internal reference is needed."
		if len(result.Open) > 0 {
			line = "OpenBox needs a choice for a specific action: " + strconv.Itoa(len(result.Open)) + " are waiting (" +
				strings.Join(result.Open, "; ") + "). Nothing was approved. Present each one's choices in this chat, by its label; no internal reference is needed."
		}
	}
	if result.Status == constraints.DriftApplied {
		switch result.Form {
		case constraints.DriftAckDecline:
			line += " Do not retry the declined action or ask for the same approval again."
		case constraints.DriftAckTask:
			line += " Continue with the updated goal and its existing restrictions. Retry the held action if still needed; no extra developer message is required."
		default:
			line += " The session goal is unchanged. Continue now and retry the held action if still needed; no extra developer message is required."
		}
	}
	return line
}
