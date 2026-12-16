package hookflow

import (
	"context"
	"io"
	"log"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// WarnedAboutCurrentRule identifies an exact finding already reported for
// this action. Its copy in a later evaluation can share that warning.
func (r PerCallResult) WarnedAboutCurrentRule(uid string) bool {
	return uid != "" && slices.Contains(r.exactWarned, uid)
}

// CollectPersonalJudgements forwards ready findings from earlier tool calls on
// model-facing hooks that do not evaluate a new tool action.
func CollectPersonalJudgements(ctx context.Context, logger *log.Logger, scope constraints.Scope, org *OrgGate, warn func(string)) {
	if !devconfig.Standalone() || scope.SessionID == "" {
		return
	}
	r := perCallAdvisory(ctx, nil, logger, PerCallInput{
		Scope: scope, Tool: "an earlier action", Rules: org.PerCallRules(), CurrentRules: org.PerCallRules,
	}, true)
	warn(r.Notification)
	r.Settle(logger, true)
}

func decisionRuleCategory(rule constraints.ActiveRule) string {
	if rule.Source == constraints.SourceSession {
		return "constraint"
	}
	return "rule"
}

func perCallAdvisory(ctx context.Context, stdout io.Writer, logger *log.Logger, in PerCallInput, deliveryOnly bool) (res PerCallResult) {
	if in.Activity.InvocationID == "" {
		in.Activity = TraceActivityFrom(ctx)
	}
	in.Activity = in.Activity.ForEvaluation(in.Scope)
	if in.Scope.SessionID == "" || (!localConstraintsOn() && len(in.Rules) == 0) {
		return PerCallResult{}
	}
	defer func() {
		if r := recover(); r != nil {
			// The evaluation adds questions; a fault in it never blocks a call.
			logger.Printf("per-call evaluation panicked, allowing the call: %v\n%s", r, debug.Stack())
			res = PerCallResult{Notification: in.Activity.DeliverAgentNotices(gapNotice("rule", "rules_not_checked", "rule-check-unavailable", in.Tool, "The rule check could not finish.", checkUnavailableNext))}
		}
	}()
	start := time.Now()
	var f perCallFrame
	if deliveryOnly {
		state, err := constraints.Load(in.Scope)
		if err != nil || len(constraints.UndeliveredPostJudgements(state)) == 0 {
			return PerCallResult{}
		}
		f.s = state
	} else {
		recordAgentPlan(logger, in)
		var ok bool
		f, ok = newPerCallFrame(in)
		if !ok {
			return PerCallResult{}
		}
	}
	if reason := f.operationHold(); reason != "" {
		return operationDenied(stdout, logger, in, f, reason)
	}
	s, call, kind, changing, apply, uncompiled := f.s, f.call, f.kind, f.changing, f.apply, f.uncompiled
	attempt := constraints.NewAttempt(in.Tool, in.Input, in.Cwd, in.ToolUseID)
	basis := constraints.DecisionBasis(s)
	ruleBasis := ruleSnapshot(in.Rules)
	current := func(st constraints.State) bool {
		return (in.Scope.RuleDecisionsOnly || constraints.DecisionBasis(st) == basis) &&
			(in.CurrentRules == nil || ruleSnapshot(in.CurrentRules()) == ruleBasis)
	}
	considered := f.operationGaps()
	var judged []constraints.ActiveRule
	var warnings []string
	for _, r := range apply {
		if r.Method == constraints.MethodJudged {
			judged = append(judged, r)
			continue
		}
		c := Considered{RuleUID: r.UID, Label: r.Label, Source: r.Source, Method: r.Method}
		out := f.evalExact(r)
		c.Result = out.Outcome()
		switch {
		case out.Err != nil:
			c.Reason, c.Grade, c.OnUnknown = out.Err.Error(), check.GradeUnknown, check.OnUnknownAskOnce
			c.Action, c.Result = check.ActNote, "not_checked"
			warnings = append(warnings, in.Activity.DeliverAgentNotices(gapNotice("rule", "rules_not_checked", r.UID, in.Tool, "Rule "+r.Label+" could not evaluate this action.", checkUnavailableNext)))
		case c.Result == outcomeBreaks:
			c.Grade, c.Action = check.GradeProven, check.ActNote
			if r.Action == decide.ActionApprove || r.Action == decide.ActionAcknowledge {
				if approval, _ := ctx.Value(personalApprovalKey{}).(*personalApproval); approval != nil {
					approval.required = true
					break
				}
			}
			if r.Action != decide.ActionAllow {
				w := ruleWarned(in.Scope, in.ToolUseID, attempt.Fingerprint, r, f.subject())
				in.Activity.decisionFinding(w.id, decisionRuleCategory(r), r.UID)
				warning := in.Activity.DeliverAgentNotices(findingNotice("rule", r.UID, f.subject(), "The action matches rule "+r.Label+".",
					"Verify the match against "+constraints.Quoted(TruncateBytes(oneLine(r.Text), 300))+" and adjust the action if it applies."))
				warnings = append(warnings, decisionRefNote(warning, w.id))
				res.warned = append(res.warned, w)
				res.exactWarned = append(res.exactWarned, r.UID)
			}
		}
		considered = append(considered, c)
	}
	for _, r := range uncompiled {
		considered = append(considered, Considered{RuleUID: r.UID, Label: r.Label, Source: r.Source, Method: constraints.MethodUncompiled, Result: "not_checked"})
	}
	// The agent is told a rule is not checked yet once per rule revision
	// per session, not on every call while it stays so.
	var unnoticed []constraints.ActiveRule
	for _, r := range uncompiled {
		if !constraints.WasShown(s, constraints.ShownNotChecked, r.UID, r.RevisionUID) {
			unnoticed = append(unnoticed, r)
		}
	}
	for _, rule := range unnoticed {
		warnings = append(warnings, in.Activity.DeliverAgentNotices(gapNotice("rule", "rules_not_checked", rule.UID, in.Tool,
			"Rule "+rule.Label+" has no ready check for this action.",
			"Compare the action with the rule. If the rule still has no ready check, review its configuration in OpenBox.")))
	}
	if len(unnoticed) > 0 {
		res.warn("some session rules could not be checked")
		if _, err := constraints.Update(in.Scope, func(st *constraints.State) error {
			at := time.Now().UTC().Round(0)
			for _, r := range unnoticed {
				constraints.MarkShown(st, constraints.ShownNotChecked, r.UID, r.RevisionUID, at)
			}
			return nil
		}); err != nil {
			logger.Printf("local constraints: record the not-checked notice: %v", err)
		}
	}

	goal := ""
	goalEligible := in.AlignmentPolicy != "off" && localConstraintsOn() && s.EffectiveGoal().Status != constraints.GoalComplete
	if changing && goalEligible {
		goal = s.EffectiveGoal().Text
	}
	observing := observedShell(in.Tool) && in.ToolUseID != "" && localConstraintsOn()

	var items []constraints.BatchItem
	var judgedItems []constraints.JudgedItem
	// Every rule active now, applicable to this call or not: an earlier
	// call's verdict is acted on only for the revision it was judged on.
	currentRules := map[string]constraints.ActiveRule{}
	for _, r := range activeRules(in.Rules, s) {
		currentRules[r.UID] = r
	}
	capture, captureErr := devconfig.ResolveContentCaptureFor(in.Scope.Provider)
	canStage := captureErr == nil && capture && !in.Activity.ContentPrivate
	judgedResult := "judged_after"
	if !canStage {
		judgedResult = "not_checked"
	}
	for _, r := range judged {
		items = append(items, constraints.BatchItem{ID: r.UID, Criterion: r.Text})
		judgedItems = append(judgedItems, constraints.JudgedItem{UID: r.UID, Revision: r.RevisionUID, Label: r.Label, Text: r.Text, Source: r.Source})
		considered = append(considered, Considered{RuleUID: r.UID, Label: r.Label, Source: r.Source, Method: constraints.MethodJudged, Result: judgedResult})
	}
	if goal != "" {
		considered = append(considered, Considered{RuleUID: constraints.GoalItemID, Label: "goal", Source: constraints.SourceSession, Method: "goal", Result: judgedResult})
	}
	if !canStage && !in.Activity.ContentPrivate && (len(items) > 0 || goal != "") {
		warnings = append(warnings, in.Activity.DeliverAgentNotices(gapNotice("rule", "evidence_withheld", "model-check-unavailable", f.subject(),
			"The deferred rule or goal check has no retained tool content.",
			"Verify this action against the current goal and applicable rules before proceeding.")))
	}
	var reuse *constraints.PostReuse
	if changing && localConstraintsOn() && canStage {
		reuse = constraints.PreparePostReuse(call.Changes, func(body string) string {
			return TruncateBytes(redact(body), 12000)
		})
	}
	var stage *constraints.PostJudgement
	if canStage && (len(items) > 0 || goal != "" || observing || reuse != nil) {
		s.Selection = constraints.TurnSelection(ctx, in.Scope, s)
		basis = constraints.DecisionBasis(s)
		id := in.ToolUseID
		if observedShell(in.Tool) {
			id = stagedShellID(ctx, in.Scope, in.ToolUseID)
		}
		if id == "" {
			id = attempt.Fingerprint
		}
		reasoning, firstMessage, plan := "", "", []string(nil)
		if goal != "" || observing && goalEligible {
			plan, firstMessage = s.AgentPlan, s.FirstMessageForGoal()
			if in.Reasoning != nil {
				reasoning = PrepareReasoning(in.Reasoning())
			}
		}
		observation := ""
		if goal != "" {
			effect := classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)
			observation = structuralGoalEvidence(in.Scope.Provider, s, effect.DriftChanges())
		}
		stage = &constraints.PostJudgement{ID: id, Fingerprint: attempt.Fingerprint, Tool: in.Tool, Trigger: f.trigger(),
			Remote: f.external != nil && len(f.call.Changes) == 0, Inferred: f.inferredOnly(),
			// The call content is redacted before it is stored: a staged
			// judgement keeps no secret, recorded session or not.
			Request: constraints.BatchRequest{Action: goalActionEvidence(f.action(), observation), Reasoning: reasoning, Plan: plan, FirstMessage: firstMessage, Items: items, Goal: goal, Changing: changing, Fingerprint: attempt.Fingerprint},
			Rules:   judgedItems, Reuse: reuse, GoalRevision: s.EffectiveGoal().Revision, At: time.Now().UTC(),
			ObserveGoal: observing && goalEligible && s.EffectiveGoal().Text != ""}
	}

	// A background judgement belongs to the earlier action. Report it
	// once with the next hook's model context and keep its evidence.
	var seen []string
	var flagged []constraints.DriftResult
	var passedGoal, warnedGoal, warnedConstraint bool
	var goalAssessment string
	resolveJudged := currentJudgedRules(in, s, currentRules)
	for _, j := range constraints.UndeliveredPostJudgements(s) {
		seen = append(seen, j.ID)
		if reuse := j.ReuseFinding; reuse != nil {
			c := Considered{RuleUID: reuse.ConstraintUID, Label: "component reuse", Source: constraints.SourceSession,
				Method: constraints.MethodJudged, Result: reuse.Result, Reason: reuse.Reason}
			switch reuse.Result {
			case constraints.ResultViolation, constraints.ResultAdvisory:
				c.Action = check.ActNote
				warnings = append(warnings, in.Activity.DeliverAgentNotices(findingNotice("rule", "component-reuse", judgedSubject(j),
					"The check found a possible duplicate of an existing component.",
					"Compare the changed component with the existing implementation and reuse it if it fits.")))
			case constraints.ResultUnavailable:
				c.Grade, c.Action = check.GradeUnknown, check.ActNote
				warnings = append(warnings, in.Activity.DeliverAgentNotices(gapNotice("rule", "judge_undecided", "component-reuse", judgedSubject(j),
					"The component reuse check could not decide.", checkUnavailableNext)))
			}
			considered = append(considered, c)
		}
		if j.Status == constraints.PostJudgeFailed {
			if j.Code == constraints.JudgedStale {
				continue
			}
			considered = append(considered, judgeFailed(j))
			warnings = append(warnings, in.Activity.DeliverAgentNotices(gapNotice("rule", "judge_unavailable", "judgement-unavailable", judgedSubject(j),
				"The configured rule or goal model could not evaluate this earlier action.", checkUnavailableNext)))
			if j.Request.Goal != "" {
				constraints.EmitCheckOccurrence(*goalJudgeCoverage(in.Scope, j.GoalRevision, j.Code))
			}
			continue
		}
		for _, iv := range j.Verdicts.Items {
			ri, _ := j.Rule(iv.ID)
			r, active := resolveJudged(ri)
			c := Considered{RuleSet: ri.RuleSet, RuleUID: ri.UID, Label: ri.Label, Source: ri.Source, Method: constraints.MethodJudged, Result: iv.Result, Reason: redact(iv.Reason)}
			switch {
			case !active || r.RevisionUID != ri.Revision:
				c.Result = "stale"
			case iv.Result == constraints.TextUnsure:
				c.Result, c.Grade, c.Action = "not_checked", check.GradeUnknown, check.ActNote
				warnings = append(warnings, in.Activity.DeliverAgentNotices(gapNotice("rule", "judge_undecided", r.UID, judgedSubject(j), "Rule "+r.Label+" did not reach a reliable result.", checkUnavailableNext)))
			case iv.Result == constraints.TextBreaks && r.Action != decide.ActionAllow:
				warnedConstraint = true
				c.Result, c.Action = "notified", check.ActNote
				w := ruleWarned(in.Scope, "", j.ID, r, judgedSubject(j))
				a := in.Activity
				// This notice may ride another tool call. Its identity does not
				// prove which native thread produced the earlier action.
				a.Correlation.ToolCallID = ""
				a.decisionFinding(w.id, decisionRuleCategory(r), r.UID)
				warning := in.Activity.DeliverAgentNotices(findingNotice("rule", r.UID, judgedSubject(j), "Rule "+judgedRuleLabel(ri)+" may be violated. "+goalReason(iv.Reason)+".",
					"Compare the change with "+constraints.Quoted(TruncateBytes(oneLine(r.Text), 300))+
						" and correct the change if the rule applies."))
				warnings = append(warnings, decisionRefNote(warning, w.id))
				res.warned = append(res.warned, ruleWarned(in.Scope, in.ToolUseID, j.ID, r, judgedSubject(j)))
			}
			considered = append(considered, c)
		}
		if g := j.Verdicts.Goal; g != nil {
			c := Considered{RuleUID: constraints.GoalItemID, Label: "goal", Source: constraints.SourceSession,
				Method: "goal", Result: g.Result, Reason: redact(g.Reason)}
			switch {
			case j.GoalRevision != s.EffectiveGoal().Revision:
				c.Result = "stale"
			case g.Result == constraints.TextOK:
				passedGoal = passedGoal || !j.WindowUncertain
			case g.Result == constraints.TextUnsure && goalEligible:
				c.Result, c.Grade, c.Action = "not_checked", check.GradeUnknown, check.ActNote
				warnings = append(warnings, in.Activity.DeliverAgentNotices(gapNotice("goal", "judge_undecided", "goal-drift", judgedSubject(j), "The goal check did not reach a reliable result.", checkUnavailableNext)))
			case g.Result == constraints.TextBreaks && goalEligible:
				warnedGoal = true
				c.Result, c.Action = "notified", check.ActNote
				if goalAssessment == "" {
					goalAssessment = redact(goalAssessmentOf(j, g.Reason))
				}
				w := goalWarned(in.Scope, "", j.ID, judgedSubject(j)+" may not serve the session goal")
				a := in.Activity
				a.Correlation.ToolCallID = ""
				a.decisionFinding(w.id, "goal", constraints.GoalItemID)
				warnings = append(warnings, decisionRefNote(goalNoticeText(s.EffectiveGoal().Text, judgedSubject(j), *g), w.id))
				res.warned = append(res.warned, goalWarned(in.Scope, in.ToolUseID, j.ID, judgedSubject(j)+" may not serve the session goal"))
				flagged = append(flagged, postGoalFlag(s, j))
			}
			considered = append(considered, c)
		}
	}
	res.scope = in.Scope
	if stage != nil || passedGoal || len(flagged) > 0 || len(sessionUncompiled(uncompiled)) > 0 {
		pending := constraints.NewUID()
		queueFull := false
		_, err := constraints.Update(in.Scope, func(st *constraints.State) error {
			if !current(*st) {
				return constraints.ErrAttemptUnavailable
			}
			if passedGoal {
				constraints.NoteGoalPassed(st, time.Now().UTC().Round(0))
			}
			now := time.Now().UTC().Round(0)
			for _, flag := range flagged {
				constraints.FlagDrift(st, flag, "", "", now)
			}
			if changing {
				flagPerCall(st, call.Changes, nil, sessionUncompiled(uncompiled), in.ToolUseID, pending, now)
			}
			if stage != nil {
				if constraints.StagePostJudgement(st, *stage) {
					res.staged = stage.ID
				} else {
					queueFull = true
				}
			}
			return nil
		})
		if err != nil {
			logger.Printf("local constraints: record judgement evidence: %v", err)
			warnings = append(warnings, in.Activity.DeliverAgentNotices(gapNotice("rule", "rules_not_checked", "rule-state-unavailable", in.Tool, "The rule state changed or could not be saved during evaluation.", checkUnavailableNext)))
		} else {
			res.pending = pending
		}
		if queueFull {
			if stage.Request.Goal != "" {
				constraints.EmitCheckOccurrence(*goalJudgeCoverage(in.Scope, stage.GoalRevision, constraints.JudgedQueueFull))
			}
			warnings = append(warnings, in.Activity.DeliverAgentNotices(gapNotice("rule", "judge_unavailable", "judgement-unavailable", in.Tool, "The rule and goal judgement queue is full.", checkUnavailableNext)))
		}
	}
	res.notified = seen
	res.Considered = considered
	warnings = slices.DeleteFunc(warnings, func(w string) bool { return w == "" })
	res.Notification = JoinNotes(res.Notification, boundedWarningContext(redact(strings.Join(warnings, "\n\n"))))
	res.Decision = perCallAllow
	if res.Notification != "" {
		res.warn("flagged against the goal or rules")
		res.Decision = decide.ActionWarn
		in.Activity.evaluatedLocally(res.Decision, "per_call", goalAssessment)
	}
	if warnedConstraint || warnedGoal {
		home, _ := devconfig.Home()
		assessment := ""
		if warnedGoal {
			assessment = intervention.GoalDrift
		}
		recordAlignmentHistory(home, logger, in.Scope, intervention.Entry{
			Cause: alignmentCauses(warnedConstraint, warnedGoal, false), Outcome: intervention.Notify, Policy: devconfig.LocalActionNotify,
			At: time.Now().UTC(), GoalRevision: s.EffectiveGoal().Revision, ActionKey: constraints.CallActionKey(in.Tool, call.Changes, attempt),
			GoalAssessment: assessment,
		}, in.ToolUseID)
	}
	trace.Emit(trace.Record{Provider: in.Scope.Provider, SessionID: in.Scope.SessionID, Stage: trace.StagePerCall,
		Outcome: res.Decision, Summary: in.Tool, DurMS: float64(time.Since(start).Microseconds()) / 1000,
		Detail: map[string]any{"tool": in.Tool, "kind": kind, "considered": considered, "decision": res.Decision, "classified_by": f.classifiedBy}})
	return res
}
