package hookflow

import (
	"crypto/sha256"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
)

func recordAlignmentHistory(home string, logger *log.Logger, scope constraints.Scope, entry intervention.Entry, occurrence string) {
	if home == "" {
		return
	}
	if occurrence == "" {
		occurrence = entry.At.Format(time.RFC3339Nano)
	}
	entry.ID = intervention.StableID(scope.Key(), entry.Outcome, occurrence, entry.GoalRevision)
	entry.Provider, entry.SessionID = scope.Provider, scope.SessionID
	entry.SessionRef = "sref1_" + scope.Key()
	if err := intervention.Append(home, entry); err != nil {
		logger.Printf("local alignment: record intervention: %v", err)
	}
}

func stageAlignmentRetry(state *constraints.State, attempt constraints.Attempt, key string, now time.Time) {
	for i := len(state.Drift.Receipts) - 1; i >= 0; i-- {
		r := state.Drift.Receipts[i]
		if r.ActionKey != key || r.Closed() {
			continue
		}
		if r.Form == constraints.DriftAckDecline || r.At.Before(intervention.WindowStart(now, devconfig.RetentionWindow())) || r.At.After(now) {
			return
		}
		stageAlignmentPassage(state, attempt, r)
		return
	}
}

func stageAlignmentPassage(state *constraints.State, attempt constraints.Attempt, receipt constraints.DriftReceipt) {
	digest := alignmentAttempt(attempt)
	if slices.ContainsFunc(state.AlignmentRetries, func(retry constraints.AlignmentRetry) bool { return retry.Attempt == digest }) {
		return
	}
	const limit = 16
	state.AlignmentRetries = append(state.AlignmentRetries[max(0, len(state.AlignmentRetries)-limit+1):],
		constraints.AlignmentRetry{Attempt: digest, Receipt: receipt})
}

func alignmentAttempt(attempt constraints.Attempt) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(attempt.ID+"\x00"+attempt.Fingerprint)))
}

func structuralGoalAssessment(r constraints.DriftResult) string {
	switch {
	case r.Unavailable && len(r.Signals) > 0:
		return intervention.GoalBoth
	case r.Unavailable:
		return intervention.GoalUnavailable
	case len(r.Signals) > 0:
		return intervention.GoalDrift
	default:
		return ""
	}
}

func alignmentCauses(constraint, drift, judged bool) string {
	var causes []string
	if constraint {
		causes = append(causes, constraints.CauseConstraint)
	}
	if drift {
		causes = append(causes, constraints.CauseDrift)
	}
	if judged {
		causes = append(causes, constraints.CauseJudged)
	}
	return strings.Join(causes, ",")
}

// alignmentCauseText names the same causes in words for the developer.
func alignmentCauseText(constraint, drift, judged bool) string {
	var causes []string
	if constraint {
		causes = append(causes, "breaks a session rule")
	}
	if drift {
		causes = append(causes, "may drift from your goal")
	}
	if judged {
		causes = append(causes, "judged to break a rule")
	}
	return strings.Join(causes, "; ")
}

// A successful post-tool hook proves the approved change passed both the
// alignment gate and any independent gate that followed it.
func recordAlignmentRetry(home string, logger *log.Logger, scope constraints.Scope, state constraints.State, attempt constraints.Attempt, now time.Time) {
	digest := alignmentAttempt(attempt)
	for _, retry := range state.AlignmentRetries {
		r := retry.Receipt
		if retry.Attempt == digest && !r.At.Before(intervention.WindowStart(now, devconfig.RetentionWindow())) && !r.At.After(now) {
			recordAlignmentHistory(home, logger, scope, intervention.Entry{
				Cause: constraints.CauseDrift, Outcome: intervention.Retry, Policy: "block",
				At: now, QuestionID: r.QuestionID, GoalRevision: r.GoalRevision, ActionKey: r.ActionKey,
			}, r.QuestionID)
			return
		}
	}
}
