package hookflow

import (
	"context"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const protectionWarningNext = "Verify the target against the protected paths and choose an action outside the protected scope."

func protectionWarningReason(findings []constraints.Finding) string {
	var ids []string
	for _, finding := range findings {
		ids = append(ids, finding.ConstraintUID)
	}
	return "The action matches a protected path (" + strings.Join(ids, ", ") + ")."
}

func localWarning(activity TraceActivity, n AgentNotice) LocalGateResult {
	return LocalGateResult{AlignmentPolicy: devconfig.LocalActionNotify, Notification: activity.DeliverAgentNotices(n)}
}

func localAdvisory(ctx context.Context, logger *log.Logger, scope constraints.Scope, cwd, toolName string, input json.RawMessage, toolUseID string) LocalGateResult {
	tool, sid := scope.Provider, scope.SessionID
	// Explicit session protection precedes alignment's off/notify branches and
	// legacy waivers. Unknown state never authorizes a covered mutation.
	effect := classifyCall(scope, cwd, toolName, input)
	protectedChanges := effect.ProtectionChanges()
	if len(protectedChanges) > 0 {
		protectedState, err := constraints.Load(scope)
		if err != nil {
			return localWarning(TraceActivityFrom(ctx), gapNotice("rule", "rules_not_checked", "session-protection-unavailable", toolName, localGateFailedText, checkUnavailableNext))
		}
		if protectedState.Recovery != nil {
			return localWarning(TraceActivityFrom(ctx), gapNotice("rule", "rules_not_checked", "session-state-unavailable", toolName, "The session state needs recovery before the local check can read it.", checkUnavailableNext))
		}
		if findings := constraints.CheckProtection(protectedState, protectedChanges); len(findings) > 0 {
			r := localWarning(TraceActivityFrom(ctx), findingNotice("rule", "session-protection", toolName, protectionWarningReason(findings), protectionWarningNext))
			a := TraceActivityFrom(ctx).ForEvaluation(scope)
			for _, finding := range findings {
				if finding.Result == constraints.ResultViolation {
					ref := a.decisionFindingRef("constraint", finding.ConstraintUID, finding.Fingerprint)
					a.decisionFinding(ref, "constraint", finding.ConstraintUID)
					r.Notification = decisionRefNote(r.Notification, ref)
				}
			}
			return r
		}
	}
	home, _ := devconfig.Home()
	if bad, v := constraints.SelfAckViolation(toolName, input, cwd, home); bad {
		return localWarning(TraceActivityFrom(ctx), findingNotice("rule", v.Rule, toolName, "The action may affect protected OpenBox state.", protectionWarningNext))
	}

	if bad, v := constraints.ProtectedChange(protectedChanges, home); bad {
		return localWarning(TraceActivityFrom(ctx), findingNotice("rule", v.Rule, toolName, "The action may affect protected OpenBox state.", protectionWarningNext))
	}
	policy, source, policyErr := devconfig.ResolveLocalConstraintsPolicySource()
	if !policy.Enabled {
		if s, err := constraints.Load(scope); err == nil && s.AlignmentPolicy != nil && s.AlignmentPolicy.Mode != "off" {
			saveAlignmentPolicy(ctx, scope, "off", source)
		}
		return LocalGateResult{AlignmentPolicy: "off"}
	}
	constraints.SetLogger(logger)
	if localGateFault != nil {
		localGateFault()
	}

	s, err := constraints.Load(scope)
	if err != nil {
		return localWarning(TraceActivityFrom(ctx), gapNotice("rule", "rules_not_checked", "session-state-unavailable", toolName, "The local check could not read the session state.", checkUnavailableNext))
	}

	cfg := constraints.LoadDriftConfig(tool)
	effective := devconfig.LocalActionNotify
	if !cfg.On() {
		effective = "off"
	}
	// A write to a remote MCP server has no change here: the structural
	// drift signals are about files, and the goal judge (PerCallGate) sees it.
	changes := effect.Changes
	driftChanges := effect.DriftChanges()
	checks, drift := constraints.HasActiveChecks(s), constraints.DriftActive(s, cfg)
	lmstrace.Emit(trace.Record{Provider: tool, SessionID: sid, Stage: "lms.gate", Outcome: "classified",
		Summary: toolName,
		Detail: map[string]any{"tool_use_id": toolUseID, "tool_name": toolName, "changes": len(changes),
			"active_checks": checks, "drift_active": drift, "model_skipped": len(changes) == 0,
			"classified_by": effect.ClassifiedBy, "possible_targets": len(effect.PossibleTargets)}})

	if len(driftChanges) == 0 && (!checks || len(effect.PolicyChanges()) == 0) {
		return LocalGateResult{AlignmentPolicy: effective}
	}
	if s.Recovery != nil {
		// The constraints this session had are unknown: checking against an
		// empty state would allow what they forbade.
		return localWarning(TraceActivityFrom(ctx), gapNotice("rule", "rules_not_checked", "session-state-unavailable", toolName, "The session state needs recovery before the local check can read it.", checkUnavailableNext))
	}
	if !checks && !drift {
		// No goal yet, no checks: nothing holds the call while the goal is
		// being read (or cannot be, with the helper down). The developer is
		// told on their prompts that goals are not being extracted.
		if !s.CreatedAt.IsZero() {
			mode, from := alignmentMode(s, cfg, devconfig.LocalActionNotify, source)
			saveAlignmentPolicy(ctx, scope, mode, from)
		}
		return LocalGateResult{AlignmentPolicy: effective}
	}
	attempt := constraints.NewAttempt(toolName, input, cwd, toolUseID)
	key := constraints.CallActionKey(toolName, driftChanges, attempt)
	if policyErr != nil {
		return localWarning(TraceActivityFrom(ctx), gapNotice("rule", "rules_not_checked", "local-check-config", toolName, "The local check configuration could not be loaded.", checkUnavailableNext))
	}
	x := &localDecision{
		snapshot: s, reservation: toolReservationFor(ctx, scope, attempt, toolUseID), changes: changes,
		effect: effect, cfg: cfg, key: key, attempt: attempt, toolUseID: toolUseID, tool: toolName,
		notify: true, pending: constraints.NewUID(),
		policyAction: devconfig.LocalActionNotify, policySource: source,
	}
	if _, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error { return x.decideAdvisory(s, TraceActivityFrom(ctx)) }); err != nil {
		logger.Printf("local constraints: record warning evaluation: %v", err)
		return localWarning(TraceActivityFrom(ctx), gapNotice("rule", "rules_not_checked", "local-check-unavailable", toolName, localGateFailedText, checkUnavailableNext))
	}
	d, dr, notification := x.d, x.dr, x.notification
	if dr.Unchecked != "" {
		emitDriftUnchecked(tool, sid, dr)
	}
	traceLocal(sid, d)
	traceLocalDrift(sid, toolName, toolUseID, changes, dr, constraints.Finding{}, false, constraints.Eligibility{}, false, notification != "", false)
	var warned []warnedFinding
	if notification != "" {
		var reason string
		if dr.Asks() {
			reason = constraints.DriftReason(dr, s.EffectiveGoal().AreaPaths)
		}
		TraceActivityFrom(ctx).ForEvaluation(scope).evaluatedLocally("notify", traceSourceLocal, reason)
		recordAlignmentHistory(home, logger, scope, intervention.Entry{
			Cause: alignmentCauses(len(d.Notifications) > 0, dr.Asks(), false), Outcome: intervention.Notify, Policy: devconfig.LocalActionNotify,
			At: time.Now().UTC(), GoalRevision: dr.GoalRevision, ActionKey: dr.ActionKey,
			GoalAssessment: structuralGoalAssessment(dr),
		}, toolUseID)
		a := TraceActivityFrom(ctx).ForEvaluation(scope)
		for _, finding := range d.Notifications {
			if finding.Result != constraints.ResultViolation {
				continue
			}
			ref := a.decisionFindingRef("constraint", finding.ConstraintUID, finding.ID+":"+finding.Path)
			a.decisionFinding(ref, "constraint", finding.ConstraintUID)
			if ref != "" {
				notification += "\nFinding " + ref + " for constraint " + finding.DisplayID + "."
			}
		}
		if dr.Asks() {
			w := goalWarned(scope, toolUseID, dr.ActionKey, reason)
			warned = append(warned, w)
			a.decisionFinding(w.id, "goal", constraints.GoalItemID)
			if prefix, goalNote, found := strings.Cut(notification, goalWarningPrefix); found {
				notification = prefix + decisionRefNote(goalWarningPrefix+goalNote, w.id)
			}
		}
	}
	return LocalGateResult{Notification: notification, warned: warned, warnScope: scope,
		Notice:          localWarnNotice(notification, true, len(d.Notifications) > 0, dr.Asks()),
		AlignmentPolicy: effective, GoalWarned: dr.Asks(), settle: x.settler(scope, toolName), reservation: x.reservation}
}

// decideAdvisory checks the locked state without creating or consuming
// an approval, question or retry grant.
func (x *localDecision) decideAdvisory(st *constraints.State, a TraceActivity) error {
	if findings := constraints.CheckProtection(*st, x.effect.ProtectionChanges()); len(findings) > 0 {
		x.notification = a.DeliverAgentNotices(findingNotice("rule", "session-protection", x.tool, protectionWarningReason(findings), protectionWarningNext))
		return nil
	}
	now := time.Now().UTC().Round(0)
	mode, from := alignmentMode(*st, x.cfg, x.policyAction, x.policySource)
	recordAlignmentPolicy(st, mode, from, now)
	x.d = x.effect.Decide(*st, x.attempt)
	x.d.NotifyAll()
	x.dr = x.driftForCall(*st, x.effect.DriftChanges())
	x.dr.Tool = x.tool
	if x.dr.Asks() {
		x.dr.OccurrenceID = constraints.NewCheckOccurrenceID()
	}
	x.notification = advisoryLocalNotification(*st, x.d, x.dr, x.tool, a)
	if x.notification != "" && x.toolUseID != "" && !rememberAlignmentWarning(st, x.toolUseID, x.key) {
		x.notification = ""
	}
	if x.dr.Asks() {
		constraints.FlagDrift(st, x.dr, x.toolUseID, x.pending, now)
	}
	if x.dr.Unchecked != "" {
		constraints.FlagUnchecked(st, x.dr, x.toolUseID, x.pending, now)
	}
	if x.dr.Active && x.reservation.key != "" && !st.ToolAttemptHistoryGap &&
		!constraints.ReplayedToolAttempt(*st, x.reservation.key, x.attempt.Fingerprint) {
		a, err := x.reservation.propose(st)
		if err != nil {
			return err
		}
		unknown := slices.ContainsFunc(x.effect.DriftChanges(), func(fc constraints.FileChange) bool {
			return fc.Coverage == constraints.CoverageUnavailable || fc.Path == "" && fc.CanonicalPath == ""
		})
		constraints.ReserveDriftEffects(st, &a, x.dr, unknown)
		constraints.PutToolAttempt(st, x.reservation.key, a)
	} else {
		x.reservation = toolReservation{}
	}
	x.recorded = true
	return nil
}

func advisoryLocalNotification(s constraints.State, d constraints.Decision, dr constraints.DriftResult, tool string, a TraceActivity) string {
	var checked []constraints.Finding
	for _, f := range d.Notifications {
		if f.Result == constraints.ResultUnavailable {
			a.DeliverAgentNotices(gapNotice("rule", "rules_not_checked", "local-check-unavailable", tool, "The local constraint could not be checked.", checkUnavailableNext))
		} else {
			checked = append(checked, f)
		}
	}
	d.Notifications = checked
	var notification string
	if text := d.NotificationText(); text != "" {
		notification = a.DeliverAgentNotices(findingNotice("rule", "local-constraint", tool, redact(TruncateBytes(text, 2400)), verifyPolicyNext))
	}
	if dr.Asks() {
		notification = JoinNotes(notification, a.DeliverAgentNotices(findingNotice("goal", "goal-drift", tool,
			redact(TruncateBytes(constraints.DriftReason(dr, s.EffectiveGoal().AreaPaths), 2400)),
			"Compare the action with the authorized task and choose an in-scope alternative if the finding applies.")))
	}
	return notification
}
