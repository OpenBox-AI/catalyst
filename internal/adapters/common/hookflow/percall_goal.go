package hookflow

import (
	"context"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	obdecision "github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/desktopapproval"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// blockSemanticGoal holds a changing call on the goal check's flag on the
// call before it (flag), with the same session-bound drift question as
// structural drift, on every provider. Approving once never becomes an
// implicit file grant.
func blockSemanticGoal(ctx context.Context, stdout io.Writer, logger *log.Logger, in PerCallInput, rec constraints.AskRecord, flag constraints.DriftResult, attempt constraints.Attempt, reservation toolReservation, current func(constraints.State) bool) (handled, granted bool, phase constraints.AttemptPhase, claim *desktopClaim) {
	now := time.Now().UTC()
	revision, _ := strconv.Atoi(rec.RuleRevisionUID)
	changes, _ := normaliseCall(in.Scope, in.Cwd, in.Tool, in.Input)
	key := flag.ActionKey
	var desktop desktopEdit
	var brokerClaim *desktopClaim
	useDesktop := false
	defer func() {
		if claim == nil {
			brokerClaim.settle(logger, constraints.AttemptRefused)
		}
	}()
	if snapshot, err := constraints.Load(in.Scope); err == nil {
		desktop = desktopGateEdit(ctx, in.Scope, snapshot, in.Cwd, in.Tool, "goal", attempt, changes)
		for _, q := range constraints.PendingDriftQuestions(snapshot) {
			if q.Result.ActionKey == key && q.Result.GoalRevision == revision {
				brokerClaim = desktop.reserve(ctx)
				break
			}
		}
	}
	var opened *constraints.DriftPending
	declined := false
	_, err := constraints.UpdateCtx(ctx, in.Scope, func(s *constraints.State) error {
		if !current(*s) || s.EffectiveGoal().Revision != revision {
			return constraints.ErrAttemptUnavailable
		}
		// Honor unresolved decisions saved by older versions during upgrade.
		if q := latestGoalQuestion(*s, rec); q != nil && q.RuleRevisionUID == rec.RuleRevisionUID {
			if q.Answer == constraints.AskStop {
				declined = true
				return nil
			}
			if q.Fingerprint == rec.Fingerprint && constraints.AskContinued(*s, *q) {
				a, err := reservation.propose(s)
				if err != nil || !constraints.ReserveAskGrant(s, reservation.key, &a, q.ID) {
					return constraints.ErrAttemptUnavailable
				}
				constraints.PutToolAttempt(s, reservation.key, a)
				granted = true
				return nil
			}
		}
		dr := flag
		dr.Segment, dr.DecisionRevision = s.Drift.Segment, s.Drift.DecisionRevision
		declined = constraints.DriftDeclined(*s, dr)
		if declined {
			return nil
		}
		if brokerClaim != nil && brokerClaim.matchesState(*s) && !constraints.Confirmed(*s, dr, key) {
			for _, q := range constraints.PendingDriftQuestions(*s) {
				if q.Result.ActionKey == key && q.Result.GoalRevision == revision {
					a, err := reservation.propose(s)
					if err != nil {
						return err
					}
					constraints.PutToolAttempt(s, reservation.key, a)
					brokerClaim.scope = in.Scope
					brokerClaim.attempt = attempt
					brokerClaim.receipt = constraints.DriftReceipt{QuestionID: q.ID, GoalRevision: revision,
						ActionKey: key, Form: constraints.DriftAckOnce, At: now}
					granted, useDesktop = true, true
					return nil
				}
			}
		}
		if constraints.Confirmed(*s, dr, key) {
			granted = true
			for i := len(s.Drift.Receipts) - 1; i >= 0; i-- {
				if receipt := s.Drift.Receipts[i]; receipt.ActionKey == key && !receipt.Closed() {
					stageAlignmentPassage(s, attempt, receipt)
					break
				}
			}
			return nil
		}
		previous := len(constraints.PendingDriftQuestions(*s))
		opened = constraints.CommitDrift(s, dr, true, rec.Reason, now)
		if len(constraints.PendingDriftQuestions(*s)) > previous {
			constraints.CountInterruption(s, constraints.CauseDrift)
		}
		return nil
	})
	if err == nil && granted {
		if useDesktop {
			return false, true, "", brokerClaim
		}
		return false, true, "", nil
	}
	reason := "OpenBox could not record this goal question. Retry the action to check the current task."
	questionID := ""
	if err != nil {
		logger.Printf("local alignment: record goal question: %v", err)
	} else {
		switch {
		case declined:
			reason = "The developer kept the original scope. This edit is still blocked. Continue within the current goal."
		case opened != nil && desktopapproval.Available() && desktop.hold(ctx):
			reason = desktopRetryHint
		case opened != nil:
			questionID = opened.ID
			reason = rec.Reason + "\n" + driftReplyInstructions + driftChatHint(in.Scope, questionID)
		}
	}
	stop := driftStopNotice("may drift from your goal", questionID, reason)
	contract := WithNotice(WithContext(in.Contract, "PreToolUse", in.AlignmentNote), stop)
	handled, written := localDenyWritten(stdout, logger, contract, in.Scope.SessionID, reason, "drift_or_judged", nil, in.Activity)
	if written && opened != nil {
		emitDriftOccurrence(in.Scope.Provider, in.Scope.SessionID, opened.Result, "ask")
	}
	if handled {
		home, _ := devconfig.Home()
		occurrence := questionID
		if occurrence == "" {
			occurrence = in.ToolUseID
		}
		recordAlignmentHistory(home, logger, in.Scope, intervention.Entry{Cause: constraints.CauseDrift, Outcome: intervention.Blocked, GoalAssessment: intervention.GoalDrift,
			Policy: in.AlignmentPolicy, GoalRevision: revision, QuestionID: questionID, At: now, ActionKey: key, InvocationID: in.Activity.InvocationID}, occurrence)
	}
	return handled, false, denialPhase(written), nil
}

// latestGoalQuestion is the newest goal question about rec's file that is
// not superseded, or nil.
func latestGoalQuestion(s constraints.State, rec constraints.AskRecord) *constraints.AskRecord {
	for i := len(s.Asks.Records) - 1; i >= 0; i-- {
		q := &s.Asks.Records[i]
		if !q.Superseded && q.Method == rec.Method && q.RuleUID == rec.RuleUID && q.Path == rec.Path {
			return q
		}
	}
	return nil
}

// Goal and judged-rule messages name four things: the check (the goal or
// the rule, in plain words), what triggered it (the earlier call's file,
// remote action or command), why (the model's one-sentence reason, and for
// the goal what it saw the change do) and what to do. Each is at most four
// lines.

// goalReason is the model's reason as a clause, or says it gave none.
func goalReason(reason string) string {
	reason = strings.TrimSuffix(strings.TrimSpace(firstLine(reason)), ".")
	if reason == "" {
		return "the model gave no reason"
	}
	return TruncateBytes(reason, 400)
}

// goalAssessmentOf is the timeline's reason for a goal verdict: the
// model's reason, or the flagged change when it gave none.
func goalAssessmentOf(j constraints.PostJudgement, reason string) string {
	if r := strings.TrimSpace(reason); r != "" {
		return r
	}
	return j.Trigger + " may not serve the session goal; the model gave no reason"
}

// goalNoticeText is what the agent is told about an earlier change the goal
// check flagged, in notify mode and as the first answer to a flag in block
// mode: the change, the goal, why, what the model saw the change do, and what
// to do. It asks nothing of the developer.
func goalNoticeText(goal, trigger string, g constraints.ItemVerdict) string {
	text := fmt.Sprintf("OpenBox goal check: %s may not serve the session goal (%s).\nWhy: %s.",
		trigger, constraints.Quoted(TruncateBytes(strings.TrimSuffix(strings.TrimSpace(goal), "."), 300)), goalReason(g.Reason))
	if obs := goalObservation(g); obs != "" {
		text += "\nObservation: " + obs + "."
	}
	return text + "\nIf it is needed, say why; otherwise undo it."
}

// goalObservation is the model's account of what the change does, as a
// clause, or "" when it gave none or it only repeats the reason.
func goalObservation(g constraints.ItemVerdict) string {
	obs := strings.TrimSuffix(strings.TrimSpace(firstLine(g.Observation)), ".")
	if obs == "" || strings.EqualFold(obs, strings.TrimSuffix(strings.TrimSpace(firstLine(g.Reason)), ".")) {
		return ""
	}
	return TruncateBytes(obs, 300)
}

// goalHeldEnding is the last line of a reminder carried by a hold, for an
// agent whose call cannot be given a note: the call has not run, and the same
// call made again is not held again.
const goalHeldEnding = "OpenBox held this call once so you see this; it has not run. If it is needed, make the same call again and say why; otherwise do not make it."

// goalHeldReason is the reminder of a call held once, redacted and within
// budget bytes, its last line (what the agent does next) never cut.
func goalHeldReason(texts []string, budget int) string {
	body := RedactText(obdecision.NewRedactor(), strings.Join(texts, "\n\n"))
	if room := budget - len(goalHeldEnding) - 1; budget > 0 && len(body) > room {
		body = TruncateBytes(body, max(room, 0))
	}
	return body + "\n" + goalHeldEnding
}

// goalQuestionText is the question a goal check puts to the developer before
// the next changing call: the agent was already reminded of an earlier flag,
// or this call cannot be undone.
func goalQuestionText(goal, trigger string, g constraints.ItemVerdict, irreversible bool) string {
	text := fmt.Sprintf("You asked: %s. The agent's last change, %s, may not serve that goal.\nWhy, the goal check says: %s.",
		TruncateBytes(strings.TrimSuffix(strings.TrimSpace(goal), "."), 300), trigger, goalReason(g.Reason))
	if obs := goalObservation(g); obs != "" {
		text += "\nObservation: " + obs + "."
	}
	return text + "\n" + goalAskWhy(irreversible) + " Is that still what you want?"
}

// goalOpenReminderLine is the line a question asked on an open reminder
// puts where a fresh flag would show the model's assessment.
const goalOpenReminderLine = "The agent was reminded of an earlier change that may not serve the goal, and no check has passed since."

// goalAskWhy says why the developer is asked rather than the agent told:
// the agent was reminded of a flag already, or its next step cannot be undone.
func goalAskWhy(irreversible bool) string {
	if irreversible {
		return "The agent's next step cannot be undone."
	}
	return "The agent was already reminded once."
}

// goalAssessmentLines is the model's account of a flag, as the lines a goal
// question shows under its "Assessment:".
func goalAssessmentLines(g constraints.ItemVerdict) string {
	text := "Assessment: " + goalReason(g.Reason) + "."
	if obs := goalObservation(g); obs != "" {
		text += "\nObservation: " + obs + "."
	}
	return text
}

// judgedWarning is the notify-mode warning about an earlier call a judged
// rule flagged.
func judgedWarning(j constraints.PostJudgement, r constraints.JudgedItem, reason string) string {
	return fmt.Sprintf("OpenBox rule %s: %s may break %s.\nWhy: %s.\n"+
		"Next: if it does, undo it; if it does not, continue.",
		judgedRuleLabel(r), judgedSubject(j), constraints.Quoted(TruncateBytes(oneLine(r.Text), 300)), goalReason(reason))
}

// judgedAfterQuestion is the question a judged rule's break on an earlier
// call puts to the developer before the next changing call.
func judgedAfterQuestion(j constraints.PostJudgement, r constraints.JudgedItem, reason string) string {
	if len(j.WindowMembers) > 0 {
		return fmt.Sprintf("The changes observed %s may break %s. Why: %s. Go ahead with the next change?", judgedSubject(j), judgedRuleLabel(r), goalReason(reason))
	}
	return fmt.Sprintf("The agent's last change, %s, may break %s.\nWhy, the check says: %s.\nGo ahead with the next change anyway?",
		j.Trigger, constraints.Quoted(TruncateBytes(oneLine(r.Text), 300)), goalReason(reason))
}

// VerdictNotChecked is the governance verdict of a silent note: a check
// that could not decide, recorded with its reason for the timeline and the
// desktop app, never shown to the agent or asked.
const VerdictNotChecked = "not_checked"

// notCheckedReason says why a post-call judgement of an earlier change has
// no verdict.
func notCheckedReason(j constraints.PostJudgement) string {
	why := "the model did not answer (" + j.Code + ")"
	switch j.Code {
	case constraints.JudgedStale:
		why = "the goal or a rule changed before it was judged"
	case lms.CodeRefusal:
		why = "the model refused to judge this call (" + j.Code + ")"
	}
	return "Not checked against the goal: " + j.Trigger + "; " + why + "."
}

// judgeFailed records a judgement that got no verdict: a silent note with
// its reason code, never a question or a notice.
func judgeFailed(j constraints.PostJudgement) Considered {
	return Considered{RuleUID: constraints.GoalItemID, Label: "goal", Source: constraints.SourceSession, Method: "goal",
		Result: "not_checked", Reason: j.Code, Grade: check.GradeUnknown, OnUnknown: check.OnUnknownAskOnce,
		Action: check.Act(check.ActNote, check.GradeUnknown, check.OnUnknownAskOnce, false)}
}

// postGoalFlag is the goal check's flag on the earlier call a judgement is
// about, as a drift signal: its trigger is the path the developer is shown,
// and its action key is that call's.
func postGoalFlag(s constraints.State, j constraints.PostJudgement) constraints.DriftResult {
	sg := constraints.DriftSignal{Kind: constraints.SignalGoalJudge}
	r := constraints.DriftResult{OccurrenceID: constraints.NewCheckOccurrenceID(), Active: true,
		GoalRevision: j.GoalRevision, Segment: s.Drift.Segment, DecisionRevision: s.Drift.DecisionRevision,
		ActionKey: "goal_judge\x00" + j.Fingerprint, Tool: j.Tool}
	if j.Remote {
		r.Remote = j.Trigger
	} else {
		sg.Path = j.Trigger
	}
	r.Signals = []constraints.DriftSignal{sg}
	return r
}

// trigger is what the call changes, as the developer is shown it: its first
// file, its remote action, or its command's first line.
func (f perCallFrame) trigger() string {
	for _, fc := range f.call.Changes {
		p := fc.CanonicalPath
		if p == "" {
			p = fc.Path
		}
		if p != "" {
			return TruncateBytes(constraints.ShownPath(p, f.s.ProjectRoot), 240)
		}
	}
	if f.external != nil {
		return TruncateBytes(f.external.String(), 240)
	}
	if cmd := firstLine(f.call.Input.Action.Command); cmd != "" {
		return "running `" + TruncateBytes(RedactText(obdecision.NewRedactor(), cmd), 120) + "`"
	}
	return f.call.Input.Action.Tool
}

// structuralGoalEvidence describes available observations for the Model Judge.
func structuralGoalEvidence(provider string, state constraints.State, changes []constraints.FileChange) string {
	drift := constraints.EvaluateDrift(state, changes, constraints.LoadDriftConfig(provider))
	if !drift.Asks() {
		return ""
	}
	return TruncateBytes(redact(constraints.DriftReason(drift, state.EffectiveGoal().AreaPaths)), 600)
}

func goalActionEvidence(action, observation string) string {
	if observation == "" {
		return redact(action)
	}
	return "Structural observations to consider as evidence:\n" + observation + "\n\nAction:\n" + redact(action)
}
