package hookflow

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/usageanalytics"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

var (
	driftReference   = regexp.MustCompile("(?i)^\\s*(?:for\\s+)?(D-[0-9A-F]{16})[:,]?\\s+")
	driftAffirmative = regexp.MustCompile("(?i)^yes[, ]+")
	driftOnce        = regexp.MustCompile("(?i)^allow (?:(?:this|the) (?:edit|action|change) )?once(?: and (?:continue|retry))?[.!]?$")
	driftException   = regexp.MustCompile("(?i)^allow (?:this|the) (?:edit|action|change) as an exception(?: and (?:continue|retry))?[.!]?$")
	driftWrong       = regexp.MustCompile("(?i)^(?:(?:this|the) drift warning is wrong|(?:this|that)(?: work)? is already part of (?:the|my) plan)[.!]?$")
	driftDecline     = regexp.MustCompile("(?i)^(?:no|keep (?:the )?original scope|do not allow (?:this|the) (?:edit|action|change))[.!]?$")
	driftTask        = regexp.MustCompile("(?i)^(?:(?:include|add|allow) .+ (?:in|to|for) this task\\b|(?:extend|expand) (?:this task|(?:the )?scope) to include\\b)")
	continuation     = regexp.MustCompile("(?i)^(?:please )?(?:continue|retry|proceed|ok|okay|yes|do it)(?: please)?[.!]*$")
)

func parseNaturalDrift(prompt string) (id, form, reason string) {
	if len(prompt) > 4096 {
		return "", "", ""
	}
	reason = strings.Join(strings.Fields(prompt), " ")
	reason = driftAffirmative.ReplaceAllString(reason, "")
	if m := driftReference.FindStringSubmatch(reason); len(m) != 0 {
		id, reason = strings.ToUpper(m[1]), reason[len(m[0]):]
	}
	reason = driftAffirmative.ReplaceAllString(reason, "")
	switch {
	case driftOnce.MatchString(reason):
		form = constraints.DriftAckOnce
	case driftException.MatchString(reason):
		form = constraints.DriftAckException
	case driftWrong.MatchString(reason):
		form = constraints.DriftAckWrong
	case driftDecline.MatchString(reason):
		form = constraints.DriftAckDecline
	case driftTask.MatchString(reason):
		form = constraints.DriftAckTask
	}
	return id, form, reason
}

// ContinuationPrompt identifies a reply carrying no new task intent.
func ContinuationPrompt(prompt string) bool {
	return continuation.MatchString(strings.Join(strings.Fields(prompt), " "))
}

// PromptAlignmentEvaluator reserves time for the state transaction and hook
// output on a potentially actionable drift or Catalyst chat reply.
func PromptAlignmentEvaluator(e Evaluator, scope constraints.Scope, prompt string) Evaluator {
	if e.Ceiling.Gating > (driftReplyBudget + time.Second) {
		if state, err := constraints.Load(scope); err == nil && (len(constraints.PendingDriftQuestions(state)) > 0 || len(constraints.OpenCatalystQuestions(state)) > 0) {
			e.Ceiling.Gating -= driftReplyBudget + time.Second
		}
	}
	return e
}

// ResolveNaturalDrift runs after the normal prompt gate has permitted a turn.
// A provider event ID correlates replies. Only an independently trusted
// origin supplied by the adapter can authorize an ordinary-language answer.
func ResolveNaturalDrift(ctx context.Context, stdout io.Writer, logger *log.Logger, scope constraints.Scope, eventID, prompt string, trusted bool) bool {
	return resolveNaturalDrift(ctx, stdout, logger, scope, eventID, prompt, trusted, &lms.Client{Logger: logger})
}

const driftReplyInstructions = "Keep the decision entirely in the coding-agent chat, including when the user is remote on a phone. Explain the concrete action, affected files or outputs, why it paused, and what each choice permits. Use descriptive questions and the choices Allow once, This drift warning is wrong, and No. Allow once authorizes one exact retry; marking wrong accepts the same signal for this goal, while uncheckable actions remain one-shot. Security and explicit constraints still apply. Only an actual trusted user answer authorizes work. Do not ask users to understand or copy review IDs, run terminal commands, open a desktop app, or send an extra retry message. After a recorded approval, retry automatically and report the actual result."

const driftClarification = "OpenBox: the drift question is still open. Do you want to allow only this action once, change the task to include this work, keep the original goal, or say this work already fits it? Reply in your own words; no special command is needed."

func resolveNaturalDrift(ctx context.Context, stdout io.Writer, logger *log.Logger, scope constraints.Scope, eventID, prompt string, trusted bool, client *lms.Client) bool {
	if scope.SessionID == "" || !localConstraintsOn() {
		return false
	}
	if replies, dialog, err := parseBoundDialogReplies(scope, prompt, eventID); dialog {
		policy, policyErr := devconfig.ResolveLocalConstraintsPolicy()
		if policyErr != nil || policy.Action != devconfig.LocalActionBlock {
			return false
		}
		if errors.Is(err, errUnrelatedDialog) {
			return false
		}
		message := "OpenBox could not verify that chat answer. Nothing was approved." + unattendedReplyNote(ctx) + " Present fresh action choices here in chat."
		if err == nil && trusted && eventID != "" {
			message = resolveDialogDrift(ctx, scope, replies, client)
		}
		if writeErr := WriteContext(stdout, "UserPromptSubmit", message, message); writeErr != nil {
			logger.Printf("openbox dialog reply: %v", writeErr)
		}
		return true
	}
	resolved := resolveChatActionLabel(scope, prompt)
	if chatActionReply.MatchString(strings.TrimSpace(prompt)) && resolved == prompt {
		message := "OpenBox could not find that action in this session. Nothing was approved. Present the current action choices." + pendingDriftChatHints(scope)
		if err := WriteContext(stdout, "UserPromptSubmit", message, message); err != nil {
			logger.Printf("openbox action reply: %v", err)
		}
		return true
	}
	prompt = resolved
	id, form, reason := parseNaturalDrift(prompt)
	explicitID := id != ""
	legacyID, legacyForm, legacyReason, problem := constraints.ParseDriftReply(prompt)
	legacy := problem == "" || problem == constraints.DriftTooLong
	if legacy {
		id, form, reason, explicitID = legacyID, legacyForm, legacyReason, legacyID != ""
	}
	state, err := constraints.Load(scope)
	if err != nil {
		return false
	}
	open := constraints.PendingDriftQuestions(state)
	if len(open) == 0 {
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(eventID)))
		_, known, _ := explicitDriftBatch(prompt)
		for _, receipt := range state.Drift.Receipts {
			if receipt.Closed() {
				continue
			}
			if (id != "" && receipt.QuestionID == id) || (eventID != "" && receipt.EventDigest == digest) {
				if form == "" {
					form = receipt.Form
				}
				known = true
				break
			}
		}
		if !known && !legacy {
			return false
		}
	}
	policy, err := devconfig.ResolveLocalConstraintsPolicy()
	if err != nil || policy.Action != devconfig.LocalActionBlock {
		return false
	}
	write := func(message string) bool {
		if err := WriteContext(stdout, "UserPromptSubmit", message, message); err != nil {
			logger.Printf("openbox drift reply: write feedback: %v", err)
		}
		return true // delivered to the agent, but not queued as a new goal
	}
	// Origin before length: a reply that may not be the developer's is never
	// read for what it says, however long it is.
	if !trusted || eventID == "" {
		if note := unattendedReplyNote(ctx); note != "" {
			return write("OpenBox: this provider did not supply a verified developer origin and turn identity for the reply. The held action remains blocked; nothing was approved." + note + " Do not claim an approval was recorded.")
		}
		return write("OpenBox: this provider did not supply a verified developer origin and turn identity for the reply. The held action remains blocked. Explain the missing trusted-origin support in this coding-agent connection; do not claim an approval was recorded.")
	}
	if problem == constraints.DriftTooLong || len(prompt) > 4096 {
		return write("OpenBox: the reply is too long to resolve safely. Please shorten it; the drift question stays open.")
	}
	if ids, matched, valid := explicitDriftBatch(prompt); matched {
		if !valid {
			return write("OpenBox could not match that approval to specific pending actions. Nothing was approved. Present a separate chat choice for each action.")
		}
		return write(resolveDriftBatch(ctx, scope, state, eventID, prompt, ids))
	}
	redactor := decision.NewRedactor()
	reason = RedactText(redactor, reason)
	var patch *constraints.DriftGoalPatch
	if form == constraints.DriftAckTask && !legacy && len(open) > 0 {
		patch, err = constraints.ParseDriftGoalPatch(reason)
		if err != nil {
			form = ""
		} else {
			patch.Text = state.EffectiveGoal().Text + "; " + patch.Text
		}
	}
	if form == "" && !ContinuationPrompt(reason) && len(open) > 0 {
		// A reply that names no question may only answer one asked in this
		// run (ResolveDrift holds the same line): the helper is never shown
		// an earlier run's question to pick, and with none in this run the
		// prompt is the developer's next request, not an answer.
		candidates := open
		if id == "" {
			if candidates = constraints.InRunDriftQuestions(state); len(candidates) == 0 {
				return false
			}
		}
		answer, err := interpretDriftReply(ctx, client, state, candidates, RedactText(redactor, prompt))
		if err != nil {
			return write("OpenBox could not interpret that freeform answer. Nothing was approved. The explicit chat choices work without the model. " + pendingDriftChatHints(scope))
		}
		if answer.Decision == "unrelated" {
			return false
		}
		if answer.Decision == "ambiguous" {
			return write(driftClarification + pendingDriftChatHints(scope))
		}
		if id != "" && id != answer.QuestionID {
			return write(driftClarification + pendingDriftChatHints(scope))
		}
		id, form = answer.QuestionID, answer.Decision
		if form == constraints.DriftAckTask {
			patch, err = constraints.ParseDriftGoalPatch(answer.Scope)
			if err != nil {
				return write(driftClarification + pendingDriftChatHints(scope))
			}
			patch.Text = state.EffectiveGoal().Text + "; " + patch.Text
		}
	}
	if form == "" {
		return write(driftClarification + pendingDriftChatHints(scope))
	}
	req := constraints.DriftReply{
		SessionID: scope.SessionID, QuestionID: id, ExplicitID: explicitID, GoalRevision: state.EffectiveGoal().Revision,
		Form: form, Reason: reason, EventID: eventID, Fingerprint: constraints.DriftReplyFingerprint(RedactText(redactor, prompt)), Patch: patch,
	}

	result, err := applyDriftReply(ctx, scope, req)
	if err != nil {
		return write("OpenBox: the drift answer could not be saved. The action stays blocked; please send your answer again.")
	}
	if line, ok := driftNeedsConfirmation(logger, scope, prompt, req, result); ok {
		return write(line)
	}
	message := driftContinuation(result)
	if result.Status != constraints.DriftApplied && result.Status != constraints.DriftAlreadyApplied {
		message += pendingDriftChatHints(scope)
	}
	return write(message)
}

func applyDriftReply(ctx context.Context, scope constraints.Scope, req constraints.DriftReply) (constraints.DriftResolution, error) {
	var result constraints.DriftResolution
	if err := ctx.Err(); err != nil {
		return result, err
	}
	_, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.CreatedAt.IsZero() || s.Recovery != nil {
			return errors.New("session state unavailable")
		}
		result = constraints.ResolveDrift(s, req)
		return nil
	})
	if err == nil && result.Status == constraints.DriftApplied {
		usageanalytics.DecisionResolved()
	}
	return result, err
}
