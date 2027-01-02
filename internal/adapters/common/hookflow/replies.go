package hookflow

import (
	"context"
	"io"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/promptorigin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/allow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// ReplyInput is one UserPromptSubmit the reply router reads.
type ReplyInput struct {
	Activity  TraceActivity
	Contract  OutputContract
	Scope     constraints.Scope // the session's local memory
	Evaluator Evaluator
	Org       *OrgGate // nil when org mode is off
	// RunID is the wire run id an org acknowledgement is filed under
	// (Claude Code's minted run id; Codex's session id).
	RunID string
	// SessionRef is the provider session id the safety pending file is
	// keyed by.
	SessionRef string
	Prompt     string
	// EventID correlates repeated hook delivery of one provider turn.
	EventID string
	// DeveloperTyped is the adapter's positive evidence that a person
	// typed the prompt; anything else is never consumed as a reply.
	DeveloperTyped bool
	// Start is the hook's start, from which the org acknowledgement's
	// deadline is derived.
	Start time.Time
}

// reminderTag is an opening or closing system-reminder tag.
var reminderTag = regexp.MustCompile(`(?i)</?system-reminder\b`)

// TypedPrompt is what the developer typed in a prompt the adapter reported
// as typed: the prompt without the notes an app put in front of it. Every
// reader of a reply or a goal uses it. The safety scan, content capture and
// the origin check read the raw prompt, since the model reads it too. When a
// reminder tag is left, a note may have closed itself early and what follows
// it may be the note's own text, so the raw prompt is returned: it starts
// with the note and is no reply.
func TypedPrompt(prompt string) string {
	typed := promptorigin.TypedText(prompt)
	if reminderTag.MatchString(typed) {
		return prompt
	}
	return typed
}

// RouteReply consumes the developer's replies in one place, in this order:
// a local acknowledgement (`ack C-n`, `ack drift`, `ack reuse`), an org
// acknowledgement (`ack|feedback O-n`), then a safety reply (`allow S-n`).
// A reply sent to the wrong kind of id gets a usage line naming the right
// one. A reply that would make a lasting grant records nothing here: it is
// handed to the out-of-band confirmation (replyconfirm.go), and the line
// tells the developer to confirm it and then ask the agent to retry. A
// one-time answer is signed as typed, and is as forgeable as the hook's
// stdin. A reply from a session no person may be attending records nothing
// (untrustedReplyReason). It reports handled when it wrote the prompt's answer; the caller then
// returns without spooling or calling Core. A prompt it does not consume
// still notes the ticket key it names, which the org gate's lineage needs.
func RouteReply(stdout io.Writer, logger *log.Logger, in ReplyInput) (handled bool) {
	if !in.DeveloperTyped {
		return false
	}
	in.Prompt = TypedPrompt(in.Prompt)
	// Drift confirmations continue through prompt gates, then reach the agent.
	_, _, _, driftProblem := constraints.ParseDriftReply(in.Prompt)
	driftReply := driftProblem == "" || driftProblem == constraints.DriftTooLong
	if !driftReply && IsLegacyApprovalReply(in.Prompt) {
		// An answer needs a session a person may be attending, as an answer
		// to a held action does. A drift answer is checked where it is read.
		if why := untrustedReplyReason(in.Scope.Provider); why != "" {
			logger.Printf("replies: the prompt cannot answer OpenBox: %s", why)
			ctx := withPromptDistrust(context.Background(), why)
			if consumeReply(stdout, logger, in, "OpenBox: nothing was recorded."+unattendedReplyNote(ctx)) {
				return true
			}
			return false
		}
	}
	if !driftReply && localAckEvent(stdout, logger, in.Contract, in.Scope, in.Prompt, in.EventID, in.Activity.ForEvaluation(in.Scope)) {
		return true
	}
	octx, cancel := context.WithDeadline(WithTraceActivity(context.Background(), in.Activity.ForEvaluation(in.Scope)), in.Evaluator.Deadline(in.Start))
	defer cancel()
	if OrgAck(octx, stdout, logger, in.Contract, in.Evaluator, in.Org, in.RunID, in.Prompt) {
		return true
	}
	if safetyReply(stdout, logger, in) {
		return true
	}
	OrgPromptTicket(octx, in.Org, in.Prompt)
	return false
}

var (
	// allowAttempt is any prompt that starts like an allow reply.
	allowAttempt = regexp.MustCompile(`(?i)^\s*allow\s+s-(\d+)\b`)
	// ackSafetyID is an acknowledgement sent to a safety block's S-n.
	ackSafetyID = regexp.MustCompile(`(?i)^\s*(?:ack|acknowledge|feedback)\s+s-(\d+)\b`)
	// allowOrgID is an allow reply sent to a rule finding's O-n.
	allowOrgID = regexp.MustCompile(`(?i)^\s*allow\s+o-(\d+)\b`)
)

// safetyReply answers an allow reply, or a reply that names the wrong kind
// of id, and reports whether it consumed the prompt.
func safetyReply(stdout io.Writer, logger *log.Logger, in ReplyInput) bool {
	var text string
	if r, ok := allow.Parse(in.Prompt); ok {
		text = applyAllow(logger, in, r)
	} else if m := allowAttempt.FindStringSubmatch(in.Prompt); m != nil {
		id := "S-" + normaliseNumber(m[1])
		text = "OpenBox: reply allow " + id + " once or allow " + id + " always <reason>; nothing was recorded"
	} else if m := ackSafetyID.FindStringSubmatch(in.Prompt); m != nil {
		id := "S-" + normaliseNumber(m[1])
		text = "OpenBox: " + id + " is a safety block: reply allow " + id + " once or allow " + id + " always <reason>; nothing was recorded"
	} else if m := allowOrgID.FindStringSubmatch(in.Prompt); m != nil {
		id := "O-" + normaliseNumber(m[1])
		text = "OpenBox: " + id + " is a rule finding: reply ack " + id + " exception|wrong <reason>; nothing was recorded"
	} else {
		return false
	}
	return consumeReply(stdout, logger, in, text)
}

// consumeReply answers the prompt with text, so the agent never gets it, and
// reports whether it did.
func consumeReply(stdout io.Writer, logger *log.Logger, in ReplyInput, text string) bool {
	application := ApplyResult{Refused: true, WriteState: "aborted"}
	defer func() { in.Activity.ForEvaluation(in.Scope).AppliedGovernance("consumed", "safety_reply", application) }()
	line, applied := in.Contract.Render(promptDecisionBlock, text, nil)
	if len(line) == 0 {
		application.WriteState = "empty"
		return false
	}
	n, err := stdout.Write(append(line, '\n'))
	application.WriteState, application.BytesExpected, application.BytesWritten = applicationWrite(len(line)+1, n, err)
	if err != nil {
		logger.Printf("safety: write allow reply: %v", err)
		return n > 0 // a torn line still owns stdout
	}
	application.Decision, application.Emitted = applied, true
	trace.Emit(trace.Record{SessionID: in.SessionRef, Stage: trace.StageGateVerdict, Outcome: "safety_reply",
		Detail: map[string]any{"source": "safety"}})
	return true
}

func applyAllow(logger *log.Logger, in ReplyInput, r allow.Reply) string {
	home, err := devconfig.Home()
	if err == nil {
		var a allow.Applied
		if a, err = (allow.Store{Dir: store.Dir(home)}).ApplyReply(in.SessionRef, r); err == nil {
			if a.Granted {
				traceAllowLabel(in, r, a)
			}
			return a.Line
		}
	}
	// An always grant is lasting: nothing was recorded, and the developer
	// confirms it outside the chat.
	if nc, ok := needsConfirmation(err); ok {
		return requestConfirmation(logger, ConfirmRequest{Kind: ConfirmAllow, Scope: in.Scope, SessionRef: in.SessionRef, Prompt: in.Prompt}, nc)
	}
	// Still consumed: an allow the developer typed must not reach the
	// model just because it could not be stored.
	logger.Printf("safety: allow reply: %v", err)
	return "OpenBox: the allow reply could not be recorded (" + err.Error() + "); try again"
}

// traceAllowLabel traces a recorded allow reply as the safety rule's check
// label (constraints.EmitCheckLabel): an allow is unclear, whatever its
// reason says. A block that matched something is proven: the gate blocks
// on proven or unknown evidence only, and keeps no fingerprint for an
// unknown one.
func traceAllowLabel(in ReplyInput, r allow.Reply, a allow.Applied) {
	answer := constraints.AnswerAllowOnce
	if r.Kind == allow.KindAlways {
		answer = constraints.AnswerAllowAlways
	}
	grade := check.GradeUnknown
	if a.Matched {
		grade = check.GradeProven
	}
	constraints.EmitCheckLabel(constraints.CheckLabel{Provider: in.Scope.Provider, SessionID: in.SessionRef,
		Check: constraints.LabelCheckSafety, Rule: a.RuleID, Tool: a.Tool, Answer: answer, Grade: string(grade),
		OccurrenceID: a.OccurrenceID})
}

// normaliseNumber drops leading zeros from a reply id's digits.
func normaliseNumber(digits string) string {
	if n, err := strconv.Atoi(digits); err == nil {
		return strconv.Itoa(n)
	}
	return strings.TrimLeft(digits, "0")
}

// IsLegacyApprovalReply identifies explicit syntax the old hook consumed
// instead of transmitting. Keep its content private in OpenBox's evidence
// without consuming the developer's native prompt or applying a grant.
func IsLegacyApprovalReply(prompt string) bool {
	prompt = TypedPrompt(prompt)
	if _, _, ok := ParseAskReply(prompt); ok || constraints.LooksLikeAck(prompt) {
		return true
	}
	if _, ok := orgconstraints.ParseReply(prompt); ok {
		return true
	}
	if _, ok := allow.Parse(prompt); ok || allowAttempt.MatchString(prompt) || allowOrgID.MatchString(prompt) {
		return true
	}
	id, _, _, problem := constraints.ParseDriftReply(prompt)
	return id != "" && (problem == "" || problem == constraints.DriftTooLong)
}
