package main

import (
	"errors"
	"flag"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
)

const (
	// decisionKindDrift is the kind of every goal-drift pause, whichever
	// shape asked it: a drift review (D-) or a semantic goal ask (Q-).
	decisionKindDrift    = "drift"
	decisionDriftSummary = "Goal drift"
	// decisionClosedSessionEnded resolves what a sealed session left open.
	decisionClosedSessionEnded = "closed_session_ended"
	decisionAdvisoryOnly       = "advisory_only"
	// decisionExpired resolves a cloud thread's question nobody answered in time.
	decisionExpired   = "expired"
	decisionDismissed = "dismissed"
)

// desktopDecisionRationale validates a supplied rationale before any approval.
func desktopDecisionRationale(fs *flag.FlagSet, reason, provider string) (constraints.DecisionRationale, error) {
	supplied := false
	fs.Visit(func(f *flag.Flag) { supplied = supplied || f.Name == "reason" })
	if !supplied {
		return constraints.DecisionRationale{}, nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" || len(reason) > 320 || !utf8.ValidString(reason) || strings.ContainsFunc(reason, unicode.IsControl) {
		return constraints.DecisionRationale{}, errors.New("enter a reason of up to 320 UTF-8 bytes on one line")
	}
	if timeline.DecisionReasonPreview(reason) == "" {
		return constraints.DecisionRationale{}, errors.New("enter a reason containing visible text")
	}
	if capture, err := devconfig.ResolveContentCaptureFor(provider); err != nil || !capture {
		return constraints.DecisionRationale{DecisionReasonState: "withheld"}, nil
	}
	reason = timeline.DecisionReasonPreview(hookflow.RedactText(decision.NewRedactor(), reason))
	return constraints.DecisionRationale{DecisionReason: reason}, nil
}

func sessionAdvisoryOnly(tool string) bool {
	mode, _ := devconfig.ResolveModeFor(tool)
	return mode == devconfig.ModeStandalone
}

func decisionActivity(item attentionItem) time.Time {
	if item.ResolvedAt.IsZero() {
		return item.AskedAt
	}
	return item.ResolvedAt
}

// sessionDecisions is every question r's session put to the developer:
// those still waiting for an answer, newest first, and those resolved, with
// how and when, most recently resolved first. Waiting are the open rule
// asks, the open goal asks and the drift reviews of a session still open;
// resolved are the answered or closed asks, the drift receipts, and
// whatever a sealed session left open, closed when it ended. status,
// attention and its notifications all read this one list.
func sessionDecisions(r sessionRef) (waiting, resolved []attentionItem) {
	s := r.state
	sealed := !s.SealedAt.IsZero()
	advisory := sessionAdvisoryOnly(r.tool)
	goal := s.EffectiveGoal()
	// A pending transfer is visible even without an ordinary question.
	// Only the original protected prompt can authorize the operation.
	if review := s.TransferReview; !sealed && s.Recovery == nil && review != nil && review.Status == "pending" &&
		review.Binding.Digest != "" && review.Binding.Expires > time.Now().UnixNano() {
		ref := r.token()
		id := "transfer-" + time.Unix(0, review.Binding.Expires).UTC().Format("20060102T150405.000000000")
		waiting = append(waiting, attentionItem{
			ID: ref + ":" + id, QuestionID: id, SessionRef: ref, Provider: r.tool,
			Kind: "transfer", Summary: "Review a pending transfer", AskedAt: s.UpdatedAt.UTC(),
			Action: attentionAction{Type: "open_session", SessionRef: ref},
		})
	}
	if binding := s.FollowThrough.Pending; binding != "" {
		ref := r.token()
		a := attentionAction{Type: "open_session", SessionRef: ref}
		// This enables opening a prompt only. The decision command checks the live
		// checkout before prompting and again under lock before release.
		if handoffBindingPattern.MatchString(binding) {
			a.Type = "review_handoff"
			a.QuestionID = binding
		}
		reviews := slices.DeleteFunc(hookflow.SessionRuleReviews(s), func(v hookflow.RuleReview) bool { return !v.Outstanding })
		reason := hookflow.ReviewSummary(reviews)
		if binding == "unverified" {
			reason = "Catalyst could not verify the rules and checkout. Open the session and retry verification."
		}
		waiting = append(waiting, attentionItem{ID: ref + ":handoff:" + binding, QuestionID: binding, SessionRef: ref, Provider: r.tool, Kind: "handoff", Summary: "Review unresolved rules before handoff", Reason: reason, RuleReviews: reviews, AskedAt: s.UpdatedAt.UTC(), Action: a})
	}
	for _, dismissal := range s.FollowThrough.Dismissals {
		ref := r.token()
		item := attentionItem{
			ID: ref + ":handoff:" + dismissal.Binding, QuestionID: dismissal.Binding,
			SessionRef: ref, Provider: r.tool, Kind: "handoff", AskedAt: dismissal.At.UTC(),
			Summary: "Handoff dismissed", Reason: "The developer closed this request without authorizing handoff. Outstanding rules remain open.",
		}
		resolved = append(resolved, resolvedAs(item, decisionDismissed, dismissal.At))
	}
	reviews := constraints.PendingDriftQuestions(s)
	for _, p := range reviews {
		item := driftDecisionOf(r, p.ID, p.Question, p.Paths(), p.At)
		if sealed {
			resolved = append(resolved, resolvedAs(item, decisionClosedSessionEnded, s.SealedAt))
			continue
		}
		if advisory {
			resolved = append(resolved, resolvedAs(item, decisionAdvisoryOnly, time.Time{}))
			continue
		}
		if _, ok := currentDriftQuestion(s, p.ID, p.Result.GoalRevision); ok && outOfBandConfirmCapable() {
			item.Action = attentionAction{Type: "allow_drift_once", SessionRef: r.token(), QuestionID: p.ID,
				GoalRevision: p.Result.GoalRevision}
		}
		waiting = append(waiting, item)
	}
	for _, receipt := range s.Drift.Receipts {
		asked := receipt.AskedAt
		if asked.IsZero() {
			asked = receipt.At
		}
		item := driftDecisionOf(r, receipt.QuestionID, receipt.Question, receipt.Paths, asked)
		item.DecisionReason, item.DecisionReasonState = receipt.DecisionReason, receipt.DecisionReasonState
		resolved = append(resolved, resolvedAs(item, receipt.Form, receipt.At))
	}
	for _, q := range s.Asks.Records {
		item := askDecisionOf(r, q)
		switch {
		case q.Answer != "":
			item.DecisionReason, item.DecisionReasonState = q.DecisionReason, q.DecisionReasonState
			resolved = append(resolved, resolvedAs(item, askOutcome(q.Answer), q.AnsweredAt))
		case q.Superseded:
			// Only a goal ask is superseded: drift stopped asking.
			resolved = append(resolved, resolvedAs(item, constraints.DriftClosedModeChanged, q.AskedAt))
		case !constraints.AskOpen(s, q):
			// A goal ask about a goal revision the session moved past.
			form := constraints.DriftClosedGoalChanged
			if goal.Status == constraints.GoalComplete {
				form = constraints.DriftClosedGoalComplete
			}
			resolved = append(resolved, resolvedAs(item, form, laterOf(goal.UpdatedAt, q.AskedAt)))
		case sealed:
			resolved = append(resolved, resolvedAs(item, decisionClosedSessionEnded, s.SealedAt))
		case q.Method == constraints.MethodAlignmentGoal && slices.ContainsFunc(reviews, func(p constraints.DriftPending) bool {
			return p.Result.ActionKey == q.Fingerprint
		}):
			// The same action waits as a drift review, which lists it once.
		case advisory:
			resolved = append(resolved, resolvedAs(item, decisionAdvisoryOnly, time.Time{}))
		default:
			waiting = append(waiting, item)
		}
	}
	if s.CloudThread != nil {
		open, closed := cloudDecisions(r)
		waiting, resolved = append(waiting, open...), append(resolved, closed...)
	}
	sortDecisions(waiting, func(item attentionItem) time.Time { return item.AskedAt })
	sortDecisions(resolved, decisionActivity)
	return waiting, resolved
}

// sortDecisions orders items newest first by at, then by question id.
func sortDecisions(items []attentionItem, at func(attentionItem) time.Time) {
	sort.SliceStable(items, func(i, j int) bool {
		if !at(items[i]).Equal(at(items[j])) {
			return at(items[i]).After(at(items[j]))
		}
		return items[i].QuestionID < items[j].QuestionID
	})
}

// askDecisionOf is a rule ask, answered from the desktop, or a goal ask,
// answered in the agent's own session (its Allow Once is a drift review's).
func askDecisionOf(r sessionRef, q constraints.AskRecord) attentionItem {
	if q.Method == constraints.MethodAlignmentGoal {
		var paths []string
		if q.Path != "" {
			paths = []string{q.Path}
		}
		return driftDecisionOf(r, q.ID, q.Reason, paths, q.AskedAt)
	}
	return attentionItemOf(r, q)
}

// driftDecisionOf is a goal-drift pause: its question as the reason and
// its first path as the action, routed to the session that owns it.
func driftDecisionOf(r sessionRef, id, question string, paths []string, asked time.Time) attentionItem {
	ref := r.token()
	item := attentionItem{ID: ref + ":" + id, QuestionID: id, SessionRef: ref, Provider: r.tool, Kind: decisionKindDrift,
		Summary: decisionDriftSummary, Reason: question, Paths: paths, AskedAt: asked.UTC(),
		Action: attentionAction{Type: "open_session", SessionRef: ref}}
	if len(paths) > 0 {
		item.Target = paths[0]
	}
	return item
}

// resolvedAs marks item resolved with outcome at at; a resolved decision is
// only opened, never answered.
func resolvedAs(item attentionItem, outcome string, at time.Time) attentionItem {
	item.Outcome, item.ResolvedAt = outcome, at.UTC()
	item.Action = attentionAction{Type: "open_session", SessionRef: item.SessionRef}
	return item
}

// askOutcome names an ask's answer in the drift receipts' words, so every
// resolved decision reads one vocabulary.
func askOutcome(answer string) string {
	switch answer {
	case constraints.AskContinue:
		return constraints.DriftAckOnce
	case constraints.AskStop:
		return constraints.DriftAckDecline
	}
	return answer
}

func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
