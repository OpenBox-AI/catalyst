package hookflow

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/usageanalytics"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/desktopapproval"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The local constraint gate and the local acknowledge. Both run before the
// observe spool and the core gate. Extracted findings notify by default;
// a local deny or acknowledgement stops before spooling or calling Core.

// promptDecisionBlock is the refusal every prompt contract renders.
const promptDecisionBlock = "block"

// traceSourceLocal labels the trace records of the local gate.
const traceSourceLocal = "local_constraints"

// localGateFailedText is the deny a local gate that failed renders: the
// call is not let through just because the check could not finish.
const localGateFailedText = "OpenBox blocked this call: the local check failed (unavailable), so it could not be checked. Retry; if this keeps happening, run `openbox doctor`."

// localGateFault, when set, runs at the start of the local gate's work: a
// test seam for a fault inside the gate. Production leaves it nil.
var localGateFault func()

// LocalGateResult either owns the hook response or carries feedback for the
// normal gate to include in its response. A notification never owns stdout.
//
// A call the local gate let through may still be denied or asked by the
// gates after it (the per-call check, Core). What the local gate recorded
// for it (a drift reminder, a flagged change) is provisional until the
// caller knows the hook's final answer and calls Settle.
type LocalGateResult struct {
	Handled      bool
	Notification string
	// Notice is the developer's side of Notification: why the call goes on
	// with a warning.
	Notice Notice
	// AlignmentPolicy is the drift mode this call ran under (off, inactive,
	// notify, block); GoalWarned is set when notify mode already warned the
	// agent about the goal on this call; GoalApproval is the desktop app's
	// approval of this exact attempt, which the per-call goal judge honours.
	AlignmentPolicy string
	GoalWarned      bool
	GoalApproval    *alignmentApproval
	settle          func(logger *log.Logger, keep bool)
	// warned is the goal drift notify mode told the agent on this call:
	// recorded as a WARN once the answer is known to carry it.
	warned            []warnedFinding
	warnScope         constraints.Scope
	reservation       toolReservation
	desktopClaim      *desktopClaim
	finalBasis        string
	snapshotSelection lms.Selection
	autonomous        bool
}

// AutonomousJudging reports the account mode pinned for this hook.
func (r LocalGateResult) AutonomousJudging() bool { return r.autonomous }

type alignmentApproval struct {
	attempt      string
	goalRevision int
}

// Settle makes final, or drops, what the local gate recorded provisionally
// for this call. keep is the hook's final answer: the call goes on and, when
// the gate had a notification for the agent, the answer carried it
// (AnswerCarries). A drift reminder the agent never saw is then not counted
// as given, and a change that never ran is not reviewed. A result with
// nothing provisional, or one already settled, does nothing.
func (r LocalGateResult) Settle(logger *log.Logger, keep bool) {
	if r.settle != nil {
		r.settle(logger, keep)
	}
}

// AnswerCarries reports whether the hook's final answer res lets the call
// go on and, when the agent had note to be told, was written with it.
func AnswerCarries(res ApplyResult, note string) bool {
	return !res.Refused && res.Decision == "" &&
		(res.WriteState == "complete" || note == "" && res.WriteState == "empty")
}

// SettleResponse records the final response separately from delivery of a note.
func (r LocalGateResult) SettleResponse(logger *log.Logger, res ApplyResult, note string) {
	keep := AnswerCarries(res, note)
	r.Settle(logger, keep)
	if keep {
		recordWarnings(logger, r.warnScope, r.warned)
	}
	phase := responsePhase(res)
	r.reservation.settle(logger, phase)
	r.desktopClaim.settle(logger, phase)
}

// SettleBeforeDispatch handles later local checks that already wrote an answer.
func (r LocalGateResult) SettleBeforeDispatch(logger *log.Logger, res PerCallResult) {
	r.Settle(logger, false)
	res.dropIfRefused(logger, res.preflightPhase)
	r.reservation.settle(logger, res.preflightPhase)
	r.desktopClaim.settle(logger, res.preflightPhase)
}

// LocalGate runs the session's local checks on a mutating tool call: the
// compiled constraint checks, local drift, and the judged reuse check. It
// reports Handled when it owns stdout; the caller then returns without
// spooling or calling Core. Otherwise its Notification joins the normal
// gate response, after platform policy evaluation. One action
// is one deny and one interruption, whatever mix of causes it has.
//
// ctx carries the hook's deadline (Evaluator.Deadline): the extraction
// wait, the model calls and the session lock wait all end by it, and the
// core gate that may follow spends what is left of the same budget.
//
// A panic inside the gate fails closed: it is logged and the call is denied
// as unavailable, never let through to the core gate as if nothing had
// been checked, and never left to unwind into the hook's own recover (which
// exits with no output, an allow).
func LocalGate(ctx context.Context, stdout io.Writer, logger *log.Logger, c OutputContract, scope constraints.Scope, cwd, toolName string, input json.RawMessage, toolUseID string) (result LocalGateResult) {
	sid := scope.SessionID
	if sid == "" {
		return LocalGateResult{}
	}
	autonomous := AutonomousJudgingActive(scope.Provider)
	w := &countingWriter{w: stdout}
	defer func() {
		if r := recover(); r != nil {
			if _, failed := r.(Fault); failed && autonomous {
				panic(r)
			}
			if devconfig.Standalone() && !autonomous {
				logger.Printf("local constraints: the local check could not finish: %v", r)
				result = localWarning(TraceActivityFrom(ctx), gapNotice("rule", "rules_not_checked", "local-check-unavailable", toolName, localGateFailedText, checkUnavailableNext))
				return
			}
			logger.Printf("local constraints: the local gate panicked, denying the call: %v\n%s", r, debug.Stack())
			if w.n > 0 {
				if autonomous {
					panic(Fault{Cause: errors.New("local gate failed after writing a response")})
				}
				result.Handled = true // a line is already out; a second would corrupt it
				return
			}
			activity := TraceActivityFrom(ctx).ForEvaluation(scope)
			if autonomous {
				_, _ = writeAutonomousDeny(w, logger, c, scope, activity, localGateFailedText)
				result = LocalGateResult{Handled: true}
				return
			}
			result = LocalGateResult{Handled: localDeny(w, logger, c, sid, localGateFailedText, "panic", nil, activity)}
		}
	}()
	if autonomous {
		r := autonomousLocalGate(ctx, w, logger, c, scope, cwd, toolName, input)
		cfg := constraints.LoadDriftConfig(scope.Provider)
		if !r.Handled && r.AlignmentPolicy == devconfig.LocalActionBlock && cfg.On() && cfg.MaxFiles > 0 {
			budget := localGate(ctx, w, logger, c, scope, cwd, toolName, input, toolUseID, true)
			budget.autonomous = true
			return budget
		}
		return r
	}
	if devconfig.Standalone() {
		return localAdvisory(ctx, logger, scope, cwd, toolName, input, toolUseID)
	}
	return localGate(ctx, w, logger, c, scope, cwd, toolName, input, toolUseID, false)
}

// countingWriter counts what reached the hook's stdout.
type countingWriter struct {
	w io.Writer
	n int
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += n
	return n, err
}

func localGate(ctx context.Context, stdout io.Writer, logger *log.Logger, c OutputContract, scope constraints.Scope, cwd, toolName string, input json.RawMessage, toolUseID string, budgetOnly bool) LocalGateResult {
	tool, sid := scope.Provider, scope.SessionID
	// Explicit session protection precedes alignment's off/notify branches and
	// legacy waivers. Unknown state never authorizes a covered mutation.
	effect := classifyCall(scope, cwd, toolName, input)
	protectedChanges := effect.ProtectionChanges()
	if len(protectedChanges) > 0 {
		protectedState, err := constraints.Load(scope)
		if err != nil {
			return LocalGateResult{Handled: localDeny(stdout, logger, c, sid, localGateFailedText, "session_protection_unavailable", nil, TraceActivityFrom(ctx).ForEvaluation(scope))}
		}
		if protectedState.Recovery != nil {
			return LocalGateResult{Handled: localDeny(stdout, logger, c, sid, recoveryDenyText(protectedState.Recovery), "state_recovery", nil, TraceActivityFrom(ctx).ForEvaluation(scope))}
		}
		if findings := constraints.CheckProtection(protectedState, protectedChanges); len(findings) > 0 {
			return LocalGateResult{Handled: localDeny(stdout, logger, c, sid, constraints.ProtectionDenyText(findings), "session_protection", nil, TraceActivityFrom(ctx).ForEvaluation(scope))}
		}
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
	home, _ := devconfig.Home()
	if bad, v := selfProtectionViolation(toolName, input, cwd, home); bad {
		return selfProtectionDeny(ctx, stdout, logger, c, scope, toolName, v)
	}

	s, err := constraints.Load(scope)
	if err != nil {
		return LocalGateResult{}
	}
	if err := recordDriftDialog(ctx, scope, toolName, input, toolUseID); err != nil {
		return LocalGateResult{Handled: localDeny(stdout, logger, c, sid, "OpenBox could not bind the chat approval question: "+err.Error()+". Present a fresh question in this chat.", "drift_dialog", nil, TraceActivityFrom(ctx).ForEvaluation(scope))}
	}
	cfg := constraints.LoadDriftConfig(tool)
	effective := policy.Action
	if !cfg.On() {
		effective = "off"
	}
	// A write to a remote MCP server has no change here: the structural
	// drift signals are about files, and the goal judge (PerCallGate) sees it.
	changes := effect.Changes
	driftChanges := effect.DriftChanges()
	checks, drift := !budgetOnly && constraints.HasActiveChecks(s), constraints.DriftActive(s, cfg)
	lmstrace.Emit(trace.Record{Provider: tool, SessionID: sid, Stage: "lms.gate", Outcome: "classified",
		Summary: toolName,
		Detail: map[string]any{"tool_use_id": toolUseID, "tool_name": toolName, "changes": len(changes),
			"active_checks": checks, "drift_active": drift, "model_skipped": len(changes) == 0,
			"classified_by": effect.ClassifiedBy, "possible_targets": len(effect.PossibleTargets)}})
	if bad, v := constraints.ProtectedChange(protectedChanges, home); bad {
		return selfProtectionDeny(ctx, stdout, logger, c, scope, toolName, v)
	}
	if len(driftChanges) == 0 && (!checks || len(effect.PolicyChanges()) == 0) {
		return LocalGateResult{AlignmentPolicy: effective}
	}
	if s.Recovery != nil {
		// The constraints this session had are unknown: checking against an
		// empty state would allow what they forbade.
		return LocalGateResult{Handled: localDeny(stdout, logger, c, sid, recoveryDenyText(s.Recovery), "state_recovery", nil, TraceActivityFrom(ctx).ForEvaluation(scope))}
	}
	reuseRoot := ""
	if !budgetOnly {
		reuseRoot = constraints.ReuseRepoRoot(changes)
	}
	if !checks && !drift && reuseRoot == "" {
		// No goal yet, no checks: nothing holds the call while the goal is
		// being read (or cannot be, with the helper down). The developer is
		// told on their prompts that goals are not being extracted.
		if !s.CreatedAt.IsZero() {
			mode, from := alignmentMode(s, cfg, policy.Action, source)
			saveAlignmentPolicy(ctx, scope, mode, from)
		}
		return LocalGateResult{AlignmentPolicy: effective}
	}
	if p := s.PendingExtraction; p != nil && constraints.WaitApplied(ctx, scope, p.ToRevision) {
		if current, err := constraints.Load(scope); err == nil {
			s = current
		}
	}
	attempt := constraints.NewAttempt(toolName, input, cwd, toolUseID)
	key := constraints.CallActionKey(toolName, driftChanges, attempt)
	cl := &lms.Client{Logger: logger}
	if policyErr != nil {
		return LocalGateResult{Handled: localDeny(stdout, logger, c, sid, "OpenBox local configuration: "+policyErr.Error(), "configuration", nil, TraceActivityFrom(ctx).ForEvaluation(scope))}
	}
	notify := policy.Action == devconfig.LocalActionNotify

	// The model calls run outside the session lock: the judge (deadline
	// constraints.JudgeDeadline) and the drift question (deadline
	// constraints.DriftQuestionDeadline), each only on a trigger.
	var (
		jf     constraints.Finding
		elig   constraints.Eligibility
		judged bool
	)
	if reuseRoot != "" {
		s.Selection = constraints.TurnSelection(ctx, scope, s)
		idx, _ := constraints.LoadIndex(reuseRoot) // no cached index: no candidates
		elig = constraints.ForSelection(constraints.RuleFamilyComponentReuse, s.Selection, constraints.CurrentVersions())
		jf = constraints.RunJudged(ctx, constraints.ReuseCheck(s, reuseRoot), changes, idx, cl, elig)
		judged = jf.Reason != constraints.JudgedNoTrigger
	}
	x := &localDecision{snapshot: s, reservation: toolReservationFor(ctx, scope, attempt, toolUseID), changes: changes, effect: effect, cfg: cfg, key: key, attempt: attempt, toolUseID: toolUseID, tool: toolName,
		notify: notify, judged: judged, elig: elig, jf: jf, pending: constraints.NewUID(),
		policyAction: policy.Action, policySource: source, budgetOnly: budgetOnly}
	if budget, free := contextFree(c); free {
		x.heldBudget = min(reminderMaxBytes, max(budget, 1))
	}
	var claim *desktopClaim
	handedOff := false
	defer func() {
		if !handedOff {
			claim.settle(logger, constraints.AttemptRefused)
		}
	}()
	// The helper is asked for a question only when the call will ask on what
	// this read shows: a call whose signals are all new reminds instead.
	if dr := x.driftForCall(s, driftChanges); len(dr.Signals) > 0 && !notify && constraints.DriftReminded(s, dr) {
		s.Selection = constraints.TurnSelection(ctx, scope, s)
		x.question = constraints.DriftQuestion(ctx, cl, s, dr)
		x.questionDecisionRevision = dr.DecisionRevision
		x.snapshot.Selection = s.Selection
		// A call that will ask may already have the developer's Allow once
		// in the desktop app. Reserve it before taking the session lock so
		// code-signing checks do not hold up other hooks. The final
		// response settles the reservation.
		if (budgetOnly || !effect.Decide(s, attempt).Deny) && !constraints.DriftDeclined(s, dr) {
			x.desktop = desktopGateEdit(ctx, scope, s, cwd, toolName, "scope", attempt, changes)
			claim = x.desktop.reserve(ctx)
			x.taken = claim != nil
		}
	}
	if _, err := constraints.UpdateCtx(ctx, scope, x.decide); err != nil {
		// The verdict stands (fail closed on a deny); only the record of
		// it is lost, so an ack may find nothing pending.
		logger.Printf("local constraints: record decision: %v", err)
		if errors.Is(err, constraints.ErrAttemptUnavailable) || cfg.MaxFiles > 0 || x.requiresReservation {
			return LocalGateResult{Handled: localDeny(stdout, logger, c, sid, localGateFailedText, "state_recovery", nil, TraceActivityFrom(ctx).ForEvaluation(scope))}
		}
		if x.approval != nil {
			return LocalGateResult{Handled: localDeny(stdout, logger, c, sid,
				"OpenBox could not save the approval for this action. Retry the edit once the session can be saved.", "state_recovery", nil, TraceActivityFrom(ctx).ForEvaluation(scope))}
		}
		x.taken = false
		x.reservation = toolReservation{}
		x.desktop = desktopEdit{}
		tmp := s
		_ = x.decide(&tmp)
		// A hold whose pass was not stored would hold every retry again:
		// the call goes on, unreminded, as it would have before. Nothing was
		// stored, so nothing is provisional.
		x.held, x.recorded = false, false
		x.questionID = ""
		if x.approval != nil {
			// A once answer this call would spend could not be spent.
			return LocalGateResult{Handled: localDeny(stdout, logger, c, sid, localGateFailedText, "state_recovery", nil, TraceActivityFrom(ctx).ForEvaluation(scope))}
		}
	}
	d, dr, jf, deny, notification := x.d, x.dr, x.jf, x.deny, x.notification
	traceLocal(sid, d)
	traceLocalDrift(sid, toolName, toolUseID, changes, dr, jf, judged, elig, deny, notification != "", x.reminded)
	if dr.Unchecked != "" {
		// A change drift could not read is a silent note: recorded with
		// its reason for the timeline, never shown to the agent or asked.
		emitDriftUnchecked(scope.Provider, sid, dr)
		TraceActivityFrom(ctx).ForEvaluation(scope).evaluatedLocally(VerdictNotChecked, traceSourceLocal,
			"Not checked against the goal: "+constraints.UnavailableReason(dr.Unchecked)+".")
	}
	localOutcome := "allow"
	if notification != "" {
		localOutcome = "notify"
	}
	if x.reminded {
		localOutcome = "remind"
	}
	if deny {
		localOutcome = "deny"
	}
	var warningReason string
	if (localOutcome == "notify" || localOutcome == "remind") && !x.held && dr.Asks() {
		warningReason = constraints.DriftReason(dr, s.EffectiveGoal().AreaPaths)
	}
	TraceActivityFrom(ctx).ForEvaluation(scope).evaluatedLocally(localOutcome, traceSourceLocal, warningReason)
	lmstrace.Emit(trace.Record{Provider: tool, SessionID: sid, Stage: "lms.gate", Outcome: localOutcome,
		Summary: toolName + " " + dr.ReasonCode,
		Detail: map[string]any{"tool_use_id": toolUseID, "drift": dr, "judge_reason": jf.Reason,
			"judge_eligibility": elig.Verdict, "constraints": d.Findings, "notifications": d.Notifications, "action": policy.Action}})
	settle := x.settler(scope, toolName)
	if x.held {
		// The hold is this call's final answer: its reminder and pass count
		// only if the hold was written whole.
		handled, written := localDenyWritten(stdout, logger, c, sid, x.heldText, "drift_held", nil, TraceActivityFrom(ctx).ForEvaluation(scope))
		settle(logger, written)
		return LocalGateResult{Handled: handled}
	}
	if !deny {
		if notification != "" && notify {
			recordAlignmentHistory(home, logger, scope, intervention.Entry{
				Cause: alignmentCauses(len(d.Notifications) > 0, dr.Asks(), false), Outcome: intervention.Notify, Policy: policy.Action,
				At: time.Now().UTC(), GoalRevision: dr.GoalRevision, ActionKey: dr.ActionKey,
				GoalAssessment: structuralGoalAssessment(dr),
			}, toolUseID)
		}
		var warned []warnedFinding
		if notification != "" && notify && dr.Asks() {
			warned = append(warned, goalWarned(scope, toolUseID, dr.ActionKey, constraints.DriftReason(dr, s.EffectiveGoal().AreaPaths)))
		}
		approvalClaim := x.usedDesktopClaim(scope, claim)
		handedOff = approvalClaim != nil
		return LocalGateResult{Notification: notification, warned: warned, warnScope: scope, Notice: localWarnNotice(notification, notify, len(d.Notifications) > 0, dr.Asks()),
			AlignmentPolicy: effective, GoalWarned: notify && dr.Asks(),
			GoalApproval: x.approval, settle: settle, reservation: x.reservation,
			desktopClaim: approvalClaim,
			finalBasis:   x.finalBasis, snapshotSelection: x.snapshot.Selection}
	}
	kind := "constraint"
	if !d.Deny {
		kind = "drift_or_judged"
	}
	blockingDrift := dr
	if !x.driftDeny {
		blockingDrift.Signals, blockingDrift.Unavailable = nil, false
	}
	explanation := x.question
	if blockingDrift.Asks() {
		explanation = constraints.DriftExplanation(s, blockingDrift, x.changes)
	}
	text := localDenyText(d, blockingDrift, explanation, jf, x.jdeny)
	switch {
	case x.driftDeny && x.questionID != "":
		// The desktop app is one more way to answer: when it is there, it
		// shows the choice while this call waits, and a click the developer
		// made in time tells the agent to retry. The typed answers in the
		// question stay valid either way.
		if !d.Deny && !x.jdeny && desktopapproval.Available() && x.desktop.hold(ctx) {
			text = desktopRetryHint
		} else {
			text += driftChatHint(scope, x.questionID)
		}
	case x.driftDeny:
		reason := "OpenBox could not record this drift question. The edit remains blocked. Retry the edit to open a current question."
		if constraints.DriftDeclined(s, dr) {
			reason = "The developer kept the original scope. This edit is still blocked. Continue within the current goal."
		}
		text = reason
		if d.Deny {
			text = d.Reason + "\n" + text
		}
	}
	stop := driftStopNotice(alignmentCauseText(d.Deny, x.driftDeny, x.jdeny), x.questionID, text)
	handled, written := localDenyWritten(stdout, logger, WithNotice(WithContext(c, "PreToolUse", notification), stop), sid, text, kind, d.Findings, TraceActivityFrom(ctx).ForEvaluation(scope))
	if written {
		for _, o := range x.issuedFindings {
			o.Provider, o.SessionID = tool, sid
			constraints.EmitCheckOccurrence(o)
		}
		if x.driftDeny {
			emitDriftOccurrence(tool, sid, x.dr, "ask")
		}
	}
	if handled {
		occurrence := x.questionID
		if occurrence == "" {
			occurrence = toolUseID
		}
		recordAlignmentHistory(home, logger, scope, intervention.Entry{
			Cause: alignmentCauses(d.Deny, x.driftDeny, x.jdeny), Outcome: intervention.Blocked, Policy: policy.Action,
			At: time.Now().UTC(), QuestionID: x.questionID, GoalRevision: dr.GoalRevision, ActionKey: dr.ActionKey,
			GoalAssessment: structuralGoalAssessment(blockingDrift), InvocationID: TraceActivityFrom(ctx).InvocationID,
		}, occurrence)
	}
	return LocalGateResult{Handled: handled}
}

// alignmentMode is the drift mode a call runs under, with where it came
// from, as the desktop app shows it.
func alignmentMode(s constraints.State, cfg constraints.DriftConfig, mode, source string) (string, string) {
	if !cfg.On() {
		return "off", "drift-config"
	}
	if !constraints.DriftActive(s, cfg) {
		return "inactive", "no-goal"
	}
	return mode, source
}

// recordAlignmentPolicy samples the mode the running hook applied, at most
// once a minute while it stays the same.
func recordAlignmentPolicy(s *constraints.State, mode, source string, now time.Time) {
	commit := devconfig.BuildCommit()
	if p := s.AlignmentPolicy; p != nil && p.Mode == mode && p.Source == source && p.Commit == commit {
		if age := now.Sub(p.ObservedAt); age >= 0 && age < time.Minute {
			return
		}
	}
	s.AlignmentPolicy = &constraints.AlignmentPolicyObservation{Mode: mode, Source: source, ObservedAt: now, Commit: commit}
}

func saveAlignmentPolicy(ctx context.Context, scope constraints.Scope, mode, source string) {
	_, _ = constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		recordAlignmentPolicy(s, mode, source, time.Now().UTC().Round(0))
		return nil
	})
}

// rememberAlignmentWarning reports whether this call (tool use, action and
// goal revision) has not been warned yet, and remembers it: a hook the
// harness delivers twice warns once.
func rememberAlignmentWarning(s *constraints.State, toolUseID, actionKey string) bool {
	key := fmt.Sprintf("%s\x00%s\x00%d", toolUseID, actionKey, s.EffectiveGoal().Revision)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	if slices.Contains(s.AlignmentWarnings, digest) {
		return false
	}
	const limit = 16
	s.AlignmentWarnings = append(s.AlignmentWarnings[max(0, len(s.AlignmentWarnings)-limit+1):], digest)
	return true
}

// localDecision is one action's local verdict: the constraint checks, drift
// and the judged check, decided by decide inside the session lock. The
// inputs are set before the lock: snapshot is the state the model calls
// (the judge, the drift question) were made against.
type localDecision struct {
	snapshot            constraints.State
	reservation         toolReservation
	requiresReservation bool
	finalBasis          string
	changes             []constraints.FileChange
	effect              constraints.MCPEffect
	cfg                 constraints.DriftConfig
	key                 string
	attempt             constraints.Attempt
	toolUseID           string
	tool                string
	notify              bool
	judged              bool
	elig                constraints.Eligibility
	jf                  constraints.Finding
	question            string
	// questionDecisionRevision is the drift decision revision the question
	// was formulated against; a later decision asks it again.
	questionDecisionRevision uint64
	// heldBudget is set for a ContextFree contract: a reminder is then a
	// hold of heldText, at most heldBudget bytes, instead of a note.
	heldBudget int
	// pending marks what this call records before its final answer is
	// known (constraints.SettlePending); recorded is set when anything was.
	pending  string
	recorded bool
	// What the policy sample needs; taken is the desktop app's Allow once
	// for this exact call, taken before the lock (off on the fallback
	// decide after a failed state write, which must not use an approval).
	policyAction string
	policySource string
	budgetOnly   bool
	taken        bool

	d            constraints.Decision
	dr           constraints.DriftResult
	jdeny        bool
	driftDeny    bool
	reminded     bool
	held         bool
	heldText     string
	deny         bool
	notification string
	// questionID is the drift question this call opened or found open;
	// approval is the desktop app's (or a once answer's) approval of this
	// exact attempt; desktop is the app's view of the call.
	questionID     string
	issuedFindings []constraints.CheckOccurrence
	approval       *alignmentApproval
	desktop        desktopEdit
	desktopReceipt constraints.DriftReceipt
}

func (x *localDecision) usedDesktopClaim(scope constraints.Scope, claim *desktopClaim) *desktopClaim {
	if x.desktopReceipt.QuestionID == "" || claim == nil {
		return nil
	}
	claim.scope, claim.receipt, claim.attempt = scope, x.desktopReceipt, x.attempt
	return claim
}

// decide decides the action against st, the state under the lock, and
// records the decision in it. In block mode a drift signal the agent was
// not yet reminded of under the current goal reminds it and the call goes
// on; any signal it was already reminded of asks the developer. Deciding
// this here, not on the snapshot, keeps two parallel calls from both being
// the first: the reminder is recorded at once, marked pending, and counts
// for any other call from then on. A call another cause denies records no
// reminder. What a passing call records for the agent or the review (the
// reminder, the flagged change, a held pass) stays pending until the
// call's final answer settles it (settler). Only a call that already asks
// the developer can be let through by the desktop app's Allow once: the app
// never turns a first drift signal into a question.
func (x *localDecision) driftForCall(state constraints.State, changes []constraints.FileChange) constraints.DriftResult {
	drift := constraints.DecideDrift(state, changes, x.cfg, x.key, x.attempt)
	// Only an explicitly configured file limit participates in this
	// deterministic decision. Goal alignment runs through the Model Judge.
	drift.Signals = slices.DeleteFunc(drift.Signals, func(s constraints.DriftSignal) bool {
		return s.Kind != constraints.SignalFileCount
	})
	return drift
}

func (x *localDecision) decide(st *constraints.State) error {
	effect := x.effect
	effect.Changes = x.changes
	if findings := constraints.CheckProtection(*st, effect.ProtectionChanges()); len(findings) > 0 {
		x.d = constraints.Decision{Deny: true, Findings: findings, Reason: constraints.ProtectionDenyText(findings)}
		x.deny, x.taken, x.approval = true, false, nil
		return nil
	}
	if !x.desktop.matchesState(*st) ||
		constraints.ProtectionViewOf(*st).Revision != constraints.ProtectionViewOf(x.snapshot).Revision {
		x.taken = false
	}

	now := time.Now().UTC().Round(0)
	mode, from := alignmentMode(*st, x.cfg, x.policyAction, x.policySource)
	recordAlignmentPolicy(st, mode, from, now)
	if !x.budgetOnly {
		x.d = effect.Decide(*st, x.attempt)
	}
	if x.notify {
		x.d.NotifyExtracted()
		// Notify never asks: no drift or goal question stays open.
		constraints.ClearDriftQuestions(st)
		for i := range st.Asks.Records {
			if q := &st.Asks.Records[i]; q.Method == constraints.MethodAlignmentGoal {
				q.Superseded = true
			}
		}
	}
	x.approval, x.questionID, x.desktopReceipt = nil, "", constraints.DriftReceipt{}
	x.dr = x.driftForCall(*st, effect.DriftChanges())
	x.dr.Tool = x.tool
	if x.dr.Asks() {
		x.dr.OccurrenceID = constraints.NewCheckOccurrenceID()
	}
	// notify covers drift from any goal, one the developer set included:
	// who stated the goal changes what drift is measured against, not
	// whether it blocks. Only block reminds and then asks.
	blocking := x.dr
	drifted := x.dr.Asks() && !x.notify
	x.driftDeny = blocking.Asks() && !x.notify && (constraints.DriftReminded(*st, blocking) ||
		x.cfg.MaxFiles > 0 && (blocking.ReasonCode == constraints.ReasonFileBudgetUnavailable ||
			slices.ContainsFunc(blocking.Signals, func(s constraints.DriftSignal) bool { return s.Kind == constraints.SignalFileCount })))
	x.jdeny = false
	if x.judged && constraints.DecisionBasis(*st) != constraints.DecisionBasis(x.snapshot) {
		return constraints.ErrAttemptUnavailable
	}
	if x.judged {
		x.jf, x.jdeny = constraints.RecordJudged(st, x.jf, x.elig, x.attempt, now)
	}
	if x.taken && x.driftDeny && !x.d.Deny && !x.jdeny &&
		!constraints.HasDriftOnce(*st, x.dr.ActionKey) && !constraints.DriftDeclined(*st, x.dr) {
		for _, q := range constraints.PendingDriftQuestions(*st) {
			if q.Result.ActionKey == x.dr.ActionKey {
				x.desktopReceipt = constraints.DriftReceipt{QuestionID: q.ID, GoalRevision: x.dr.GoalRevision,
					ActionKey: x.dr.ActionKey, Form: constraints.DriftAckOnce, At: now}
				x.driftDeny = false
				x.approval = &alignmentApproval{attempt: alignmentAttempt(x.attempt), goalRevision: x.dr.GoalRevision}
				break
			}
		}
	}
	x.deny = x.d.Deny || x.driftDeny || x.jdeny
	x.reminded = drifted && !x.deny && x.approval == nil && (blocking.Asks() || !constraints.DriftReminded(*st, x.dr))
	x.held = x.reminded && blocking.Asks() && x.heldBudget > 0
	if x.held {
		// The agent cannot be told anything on a call that goes on: the
		// call is held once with the reminder as its reason, and its
		// identical retry passes (and is flagged then). Nothing else of the
		// call is recorded; the retry records it. The developer is not
		// interrupted.
		x.notification = ""
		x.heldText = RedactText(decision.NewRedactor(), driftReminder(*st, x.dr, x.heldBudget, heldReminderEnding))
		constraints.HoldForReminder(st, x.dr, x.attempt.Fingerprint, x.pending, now)
		x.recorded = true
		if st.Judged != nil {
			// The retry records its own advisory note for the same call.
			st.Judged.Advisory = slices.DeleteFunc(st.Judged.Advisory, func(a constraints.AdvisoryNote) bool { return a.AttemptID == x.attempt.ID })
		}
		return nil
	}
	x.notification = localNotification(*st, x.d, x.dr, x.notify, x.reminded)
	if x.notify && x.notification != "" && x.toolUseID != "" && !rememberAlignmentWarning(st, x.toolUseID, x.key) {
		// The harness delivered this call's hook again: warn once.
		x.notification = ""
	}
	if !x.deny {
		x.finalBasis = constraints.DecisionBasis(*st)
		if x.dr.Active && !x.dr.Asks() && !x.notify && x.dr.ActionKey != "" {
			if constraints.HasDriftOnce(*st, x.dr.ActionKey) {
				x.approval = &alignmentApproval{attempt: alignmentAttempt(x.attempt), goalRevision: x.dr.GoalRevision}
			}
			stageAlignmentRetry(st, x.attempt, x.dr.ActionKey, now)
		}
		x.requiresReservation = x.d.UsesOverride() || x.dr.HeldAttempt != "" ||
			constraints.HasDriftOnce(*st, x.dr.ActionKey) || constraints.JudgedAllowed(*st, x.jf) || x.approval != nil
		if !x.requiresReservation && x.cfg.MaxFiles == 0 &&
			(st.ToolAttemptHistoryGap || constraints.ReplayedToolAttempt(*st, x.reservation.key, x.attempt.Fingerprint)) {
			// Default breadth is trace evidence. A long session with no
			// more replay capacity can proceed without new effect claims.
			if st.ToolAttemptHistoryGap {
				st.Drift.CoverageGap = true
			}
			x.reservation = toolReservation{}
		}
		if x.reservation.key != "" {
			attempt, err := x.reservation.propose(st)
			if err != nil {
				return err
			}
			x.d.Record(st, now)
			constraints.ReserveHeld(st, &attempt, x.dr, x.toolUseID, x.pending, now)
			if x.dr.Active {
				unknown := slices.ContainsFunc(effect.DriftChanges(), func(fc constraints.FileChange) bool {
					return fc.Coverage == constraints.CoverageUnavailable || fc.Path == "" && fc.CanonicalPath == ""
				})
				constraints.ReserveDriftEffects(st, &attempt, x.dr, unknown)
			}
			x.requiresReservation = len(attempt.DriftGrants) > 0 || x.approval != nil
			if x.dr.Active || x.requiresReservation {
				constraints.PutToolAttempt(st, x.reservation.key, attempt)
			} else {
				x.reservation = toolReservation{}
			}
		}
		switch {
		case x.reminded:
			constraints.RemindDrift(st, x.dr, x.toolUseID, x.pending, now)
		case x.approval != nil && x.dr.Asks():
			// The developer let a repeated drift signal through in the
			// desktop app: the agent still reviews the change at the end
			// of the run.
			constraints.FlagDrift(st, x.dr, x.toolUseID, x.pending, now)
		case x.notify && x.dr.Asks():
			// Notify never asks, but the agent still reviews the change at
			// the end of the run.
			constraints.FlagDrift(st, x.dr, x.toolUseID, x.pending, now)
		}
		if x.dr.Unchecked != "" {
			// A change drift could not read is a silent note, but the
			// end-of-run review still names it.
			constraints.FlagUnchecked(st, x.dr, x.toolUseID, x.pending, now)
		}
		if x.judged {
			if constraints.JudgedAllowed(*st, x.jf) {
				constraints.FlagChange(st, constraints.FlaggedChange{Path: constraints.ShownPath(constraints.Canonical(x.jf.Path), st.ProjectRoot),
					Kind: constraints.FlagJudgedAllowed, Reason: "may duplicate an existing component; the developer let it through", ToolUseID: x.toolUseID,
					Pending: x.pending, At: now})
			}
		}
		x.recorded = true
		return nil
	}
	var causes []string
	if x.d.Deny {
		x.d.Record(st, now)
		for _, f := range x.d.Findings {
			p := st.Pending[f.DisplayID]
			x.issuedFindings = append(x.issuedFindings, findingOccurrence(constraints.LabelCheckConstraint, p))
		}
		causes = append(causes, constraints.CauseConstraint)
	}
	for _, f := range x.d.Notifications {
		delete(st.Pending, f.DisplayID)
	}
	if x.driftDeny {
		// The goal may have changed while the model was formulating the
		// question outside the session lock, or the question was never
		// asked because the snapshot showed this call as a first reminder.
		if x.question == "" || x.questionDecisionRevision != x.dr.DecisionRevision || st.EffectiveGoal().Revision != x.snapshot.EffectiveGoal().Revision {
			x.question = constraints.DriftQuestion(context.Background(), nil, *st, blocking)
		}
		open := constraints.PendingDriftQuestions(*st)
		if q := constraints.CommitDrift(st, blocking, true, x.question, now); q != nil {
			x.question, x.questionID = q.Question, q.ID
			x.dr.OccurrenceID = q.Result.OccurrenceID
			// The same question asked again is not a second interruption.
			if !slices.ContainsFunc(open, func(o constraints.DriftPending) bool { return o.ID == q.ID }) {
				causes = append(causes, constraints.CauseDrift)
			}
		}
	}
	if x.jdeny {
		if st.Judged != nil && st.Judged.Pending != nil {
			x.issuedFindings = append(x.issuedFindings, findingOccurrence(constraints.LabelCheckJudged, *st.Judged.Pending))
		}
		causes = append(causes, constraints.CauseJudged)
	}
	constraints.CountInterruption(st, causes...)
	return nil
}

// settler is how this call's provisional records end once its final answer
// is known: one short update keeps or drops them, and a kept reminder goes
// on the timeline. A call that recorded nothing provisional settles to a
// no-op, without the lock.
func (x *localDecision) settler(scope constraints.Scope, toolName string) func(*log.Logger, bool) {
	if !x.recorded {
		return func(*log.Logger, bool) {}
	}
	done := false
	return func(logger *log.Logger, keep bool) {
		if done {
			return
		}
		done = true
		// Left pending on a fault, a reminder still counts and its flag is
		// still reviewed: the safer reading of an answer that was written.
		settlePending(logger, scope, x.pending, keep)
		if keep && x.reminded {
			traceReminder(scope.Provider, scope.SessionID, toolName, x.toolUseID, x.dr, x.held)
		}
		if keep && x.notify && x.notification != "" {
			emitDriftOccurrence(scope.Provider, scope.SessionID, x.dr, "note")
			for _, f := range x.d.Notifications {
				o := findingOccurrence(constraints.LabelCheckConstraint, constraints.PendingFinding{OccurrenceID: constraints.NewCheckOccurrenceID(),
					ConstraintUID: f.ConstraintUID, Result: f.Result})
				o.Provider, o.SessionID, o.Action = scope.Provider, scope.SessionID, "note"
				constraints.EmitCheckOccurrence(o)
			}
		}
	}
}

// localNotification is what the agent is told on a call that goes on: in
// notify mode the extracted findings and any drift, with a note that nothing
// needs the developer; in block mode the drift reminder, when this call
// reminds.
func localNotification(s constraints.State, d constraints.Decision, dr constraints.DriftResult, notify, remind bool) string {
	if !notify {
		if !remind {
			return ""
		}
		return RedactText(decision.NewRedactor(), driftReminder(s, dr, reminderMaxBytes, reminderEnding))
	}
	// Reserve room for both kinds of feedback even with long extracted text.
	text := strings.TrimSpace(TruncateBytes(d.NotificationText(), 3000))
	if dr.Asks() {
		if text != "" {
			text += "\n"
		}
		text += driftReminder(s, dr, notifyMaxBytes-len(text), reminderEnding)
	}
	if text == "" {
		return ""
	}
	text = "OpenBox local review (notify):\n" + text +
		"\nCheck whether this detection is correct for the current task. If it is, correct your approach to respect the goal and constraints. If it is a false positive, explain why. This notification does not require a user acknowledgement."
	return RedactText(decision.NewRedactor(), text)
}

// Bounds of what the agent is told on a call that goes on: a block-mode
// reminder holds a whole Render block; a notification also carries the
// extracted findings.
const (
	reminderMaxBytes = constraints.RenderMaxChars + 2000
	notifyMaxBytes   = 6000
)

// reminderEnding is the last line of every drift reminder.
const reminderEnding = "If this change does not serve the goal, undo it; if it does, continue."

// heldReminderEnding is the last line of a reminder carried by a hold: the
// call has not run yet.
const heldReminderEnding = "OpenBox held this call once so you see this reminder; it has not run. If the change serves the goal, make the same call again unchanged: OpenBox's goal check will not hold it again. If it does not, do not make it."

// driftReminder tells the agent about a drift signal, within budget bytes:
// the session goal with who stated it and the active constraints (Render,
// cut to whole lines when the budget is short), one sentence per signal
// naming its file, and ending, what to do: reminderEnding for notify mode
// and block-mode reminders, heldReminderEnding for a call held once to
// carry it.
func driftReminder(s constraints.State, dr constraints.DriftResult, budget int, ending string) string {
	var signals strings.Builder
	signals.WriteString("OpenBox: this change may not serve the session goal.")
	for i, sg := range dr.Signals {
		if i == maxReminderSignals {
			fmt.Fprintf(&signals, "\nAnd %d more signals.", len(dr.Signals)-i)
			break
		}
		what := "This change"
		switch {
		case sg.Path != "":
			what = TruncateBytes(sg.Path, 512)
		case dr.Remote != "":
			what = TruncateBytes(dr.Remote, 512)
		}
		fmt.Fprintf(&signals, "\n%s %s (%s).", what, constraints.SignalReason(sg, s.EffectiveGoal().AreaPaths), sg.Kind)
	}
	if dr.Unavailable {
		fmt.Fprintf(&signals, "\nPart of this change %s: %s (%s: %s).", constraints.SignalReason(constraints.DriftSignal{Kind: constraints.SignalUnavailable}, nil),
			constraints.UnavailableReason(dr.ReasonCode), constraints.SignalUnavailable, dr.ReasonCode)
	}
	signals.WriteString(driftGuidance(s, dr))
	tail := signals.String() + "\n" + ending
	block := fitRender(s, budget-len(tail)-1)
	if block == "" {
		return tail
	}
	return block + "\n" + tail
}

// driftGuidance is one sentence per kind of signal on what to do next:
// stay in the goal's area, keep the tests, keep the dependency files.
func driftGuidance(s constraints.State, dr constraints.DriftResult) string {
	var text string
	if slices.Contains(dr.Kinds(), constraints.SignalOutsideArea) {
		if areas := s.EffectiveGoal().AreaPaths; len(areas) > 0 {
			text += "\nKeep the next change in the active scope: " + TruncateBytes(strings.Join(areas[:min(len(areas), 3)], ", "), 512) +
				". If the task requires a new area, ask the developer to update the scope."
		}
	}
	if slices.Contains(dr.Kinds(), constraints.SignalTestRemoved) {
		text += "\nPreserve the existing test coverage while making the requested change."
	}
	if slices.Contains(dr.Kinds(), constraints.SignalDependencyManifest) {
		text += "\nKeep dependency files unchanged unless the task requires a dependency change."
	}
	return text
}

// fitRender is Render within room bytes. When the whole block does not fit,
// the goal line keeps the goal's first 1200 bytes and who stated it, and
// the lines after it follow, in order, while they fit.
func fitRender(s constraints.State, room int) string {
	block := constraints.Render(s)
	if len(block) <= room {
		return block
	}
	lines := strings.Split(block, "\n")
	out := lines[0]
	if g := s.EffectiveGoal(); g.Text != "" {
		out = "OpenBox session goal (rev " + strconv.Itoa(g.Revision) + "): " + constraints.Quoted(TruncateBytes(g.Text, 1200)) + " (" + constraints.GoalOrigin(g) + ")"
	}
	out = TruncateBytes(out, max(room, 0))
	for _, l := range lines[1:] {
		if len(out)+1+len(l) > room {
			break
		}
		out += "\n" + l
	}
	return out
}

// maxReminderSignals bounds the signal sentences of one reminder.
const maxReminderSignals = 5

// traceReminder puts on the timeline that the agent was reminded instead of
// the developer being asked: each signal with its file, never file content.
func traceReminder(tool, sid, toolName, toolUseID string, dr constraints.DriftResult, held bool) {
	emitDriftOccurrence(tool, sid, dr, "note")
	var parts []string
	for _, sg := range dr.Signals {
		parts = append(parts, strings.TrimSpace(sg.Kind+" "+sg.Path))
	}
	if dr.Unavailable {
		parts = append(parts, constraints.SignalUnavailable)
	}
	lmstrace.Timeline(trace.Record{Provider: tool, SessionID: sid, Stage: "lms.drift.reminded", Outcome: "reminded",
		Summary: strings.Join(parts, "; "),
		Detail: map[string]any{"tool_use_id": toolUseID, "tool_name": toolName, "signals": dr.Signals,
			"unavailable": dr.Unavailable, "goal_revision": dr.GoalRevision, "held": held}})
}

// localDenyText is the one deny reason for an action: the constraint
// lines, then the drift question, then the reuse question, each with the
// replies the developer can type.
func localDenyText(d constraints.Decision, dr constraints.DriftResult, question string, jf constraints.Finding, jdeny bool) string {
	var b strings.Builder
	if d.Deny {
		b.WriteString(d.Reason)
	} else {
		b.WriteString("OpenBox paused this change locally:")
	}
	if dr.Asks() {
		b.WriteString("\n" + question)
		b.WriteString("\n" + driftReplyInstructions)
	}
	if jdeny {
		if jf.Result == constraints.ResultViolation {
			b.WriteString("\n" + jf.Match)
			b.WriteString("\nReply: ack reuse exception <reason> | ack reuse wrong <reason>")
		} else {
			b.WriteString("\nThe reuse check for " + jf.Match + " could not run (" + jf.Reason + ").")
			b.WriteString("\nReply: ack reuse exception <reason> (lets this one action through once)")
		}
	}
	if !d.Deny {
		b.WriteString("\nOnly the developer can reply.")
	}
	return b.String()
}

// traceLocalDrift records the drift and judged parts of a local decision.
// It never egresses.
func traceLocalDrift(sid, toolName, toolUseID string, changes []constraints.FileChange, dr constraints.DriftResult, jf constraints.Finding, judged bool, elig constraints.Eligibility, deny, notified, reminded bool) {
	if !dr.Active && !judged {
		return
	}
	outcome := "local_pass"
	if notified {
		outcome = "local_notify"
	}
	if reminded {
		outcome = "local_remind"
	}
	if deny {
		outcome = "local_deny"
	}
	detail := map[string]any{"source": traceSourceLocal, "kind": "drift_judged",
		"tool_name": toolName, "tool_use_id": toolUseID,
		"drift_signals": dr.Kinds(), "drift_unavailable": dr.Unavailable}
	if dr.FileCount > 0 {
		detail["drift_file_count"] = dr.FileCount
	}
	if dr.ReasonCode != "" {
		detail["drift_reason_code"] = dr.ReasonCode
	}
	if dr.Unavailable {
		var unavailable []map[string]string
		for _, change := range changes {
			if change.Coverage != constraints.CoverageUnavailable && (change.Path != "" || change.CanonicalPath != "") {
				continue
			}
			entry := map[string]string{"op": change.Op, "coverage": change.Coverage, "reason": change.Reason}
			if change.Path != "" {
				entry["path"] = change.Path
			}
			unavailable = append(unavailable, entry)
		}
		detail["unavailable_changes"] = unavailable
	}
	if judged {
		detail["judged"] = map[string]any{"result": jf.Result, "reason": jf.Reason, "fingerprint": jf.Fingerprint,
			"match": jf.Match, "eligibility": elig.Verdict, "evidence": elig.Evidence}
	}
	trace.Emit(trace.Record{SessionID: sid, Stage: trace.StageGateVerdict, Outcome: outcome, Detail: detail})
}

// PostToolLocal is the PostToolUse side of local constraints: a component
// file the call wrote is folded into the repo's component index, and any
// advisory note the judged check left for this action is given to the
// agent as additional context (this run's one stdout line). It reports
// whether it wrote that line. Off unless local_constraints is on.
func PostToolLocal(stdout io.Writer, logger *log.Logger, scope constraints.Scope, hook, cwd, toolName string, input json.RawMessage, toolUseID string, observed ...WorktreeEffect) (wrote bool) {
	sid := scope.SessionID
	personal := devconfig.Standalone()
	if !localConstraintsOn() {
		return false
	}
	constraints.SetLogger(logger)
	changes := constraints.Normalise(toolName, input, cwd, nil)
	var notes []string
	if len(observed) > 0 && observed[0].Outcome != "" {
		changes = observed[0].Changes
		if text, _ := DeliverNotices(personal, hook, "", observed[0].Findings); text != "" {
			notes = append(notes, text)
		}
	}
	for _, fc := range changes {
		if err := MaybeRefreshIndex(cwd, toolName, fc.Path); err != nil {
			logger.Printf("component index: refresh: %v", err)
		}
	}
	if sid == "" {
		return false
	}
	s, err := constraints.Load(scope)
	if err != nil {
		return false
	}
	// A change that ran during the end-of-run review is what the agent kept
	// or undid; the review's end records it.
	if !personal && s.Run.ReviewSent && !s.Run.ReviewDone && len(changes) > 0 && (len(observed) == 0 || observed[0].Outcome == "") {
		if _, err := constraints.Update(scope, func(st *constraints.State) error {
			constraints.RecordReviewChanges(st, changes)
			return nil
		}); err != nil {
			logger.Printf("local constraints: record review change: %v", err)
		}
	}
	// A call that ran after the developer approved it is the approval's
	// retry in the intervention history.
	a := constraints.NewAttempt(toolName, input, cwd, toolUseID)
	if !personal && len(s.AlignmentRetries) > 0 {
		home, _ := devconfig.Home()
		recordAlignmentRetry(home, logger, scope, s, a, time.Now().UTC())
	}
	if !personal && s.Judged != nil && len(s.Judged.Advisory) > 0 {
		_, _ = constraints.Update(scope, func(s *constraints.State) error {
			notes = append(notes, constraints.TakeAdvisory(s, a)...)
			return nil
		})
	}
	if len(notes) == 0 {
		return false
	}
	if err := WriteContext(stdout, hook, strings.Join(notes, "\n"), ""); err != nil {
		logger.Printf("local constraints: write advisory: %v", err)
		return false
	}
	return true
}

// localWarnNotice is what the developer is told about a call the local gate
// lets go on with a note for the agent: rule findings and drift in notify
// mode, or a goal reminder in block mode.
func localWarnNotice(notification string, notify, findings, drift bool) Notice {
	if notification == "" {
		return Notice{}
	}
	var causes []string
	if notify {
		if findings {
			causes = append(causes, "rule findings to review")
		}
		if drift {
			causes = append(causes, "may drift from your goal")
		}
	} else {
		causes = append(causes, "reminded the agent of your goal")
	}
	return Notice{Kind: NoticeWarn, Cause: strings.Join(causes, "; ")}
}

// localDenyNotice is what the developer is told about a local deny of this
// kind when the call site names nothing more specific.
func localDenyNotice(kind string) Notice {
	n := Notice{Kind: NoticeBlock}
	switch kind {
	case "self_ack":
		n.Cause = selfProtectionCause
	case "configuration":
		n.Cause = "local configuration error"
		n.Detail = "Run `openbox doctor` to see what to fix."
	case "panic", "state_recovery":
		n.Cause = "the local check could not finish"
		n.Detail = "Retry; if this keeps happening, run `openbox doctor`."
	case "drift_held":
		n.Cause = "held once to remind the agent of your goal"
		n.Detail = "If the change serves the goal, the agent can retry it unchanged."
	case "constraint":
		n.Cause = "breaks a session rule"
	case "drift_or_judged":
		n.Cause = "may drift from your goal"
	}
	return n
}

// selfProtectionDeny refuses a call a self-protection rule caught, naming
// the rule to the agent and, as the notice's reference, to the developer.
func selfProtectionDeny(ctx context.Context, stdout io.Writer, logger *log.Logger, c OutputContract, scope constraints.Scope, toolName string, v constraints.Violation) LocalGateResult {
	c = WithNotice(c, selfProtectionNotice(v))
	return LocalGateResult{Handled: localDeny(stdout, logger, c, scope.SessionID, selfProtectionText(toolName, v), "self_ack", nil, TraceActivityFrom(ctx).ForEvaluation(scope))}
}

func localDeny(stdout io.Writer, logger *log.Logger, c OutputContract, sid, reason, kind string, findings []constraints.Finding, activity ...TraceActivity) bool {
	handled, _ := localDenyWritten(stdout, logger, c, sid, reason, kind, findings, activity...)
	return handled
}

// localDenyWritten is localDeny that also reports whether the whole line
// was written, which a torn line is not.
func localDenyWritten(stdout io.Writer, logger *log.Logger, c OutputContract, sid, reason, kind string, findings []constraints.Finding, activity ...TraceActivity) (handled, written bool) {
	application := ApplyResult{Refused: true, WriteState: "aborted"}
	defer func() {
		if len(activity) > 0 {
			activity[0].AppliedGovernance("deny", traceSourceLocal, application, reason)
		}
	}()
	line, applied := withDefaultNotice(c, localDenyNotice(kind)).Render(DecisionDeny, reason, nil)
	if len(line) == 0 {
		application.WriteState = "empty"
		return false, false
	}
	n, err := stdout.Write(append(line, '\n'))
	application.WriteState, application.BytesExpected, application.BytesWritten = applicationWrite(len(line)+1, n, err)
	if application.WriteState != "complete" {
		logger.Printf("local constraints: incomplete deny response: %v", err)
		// Nothing written: the core gate still runs and decides. Part of
		// the line written: this run owns stdout, and a second document
		// after a torn one would be discarded whole (an allow on Codex).
		return n > 0, false
	}
	application.Decision, application.Emitted = applied, true
	if kind == "self_ack" {
		trace.Emit(trace.Record{SessionID: sid, Stage: trace.StageGateVerdict, Outcome: "local_deny",
			Detail: map[string]any{"source": traceSourceLocal, "kind": kind}})
	}
	logger.Printf("local constraints: denied (%s, %d finding(s))", kind, len(findings))
	return true, true
}

// traceLocal records the local decision: every finding, open or passed,
// with its id, constraint and result. It never egresses.
func traceLocal(sid string, d constraints.Decision) {
	if len(d.Findings)+len(d.Passed)+len(d.Notifications) == 0 {
		return
	}
	outcome := "local_pass"
	if len(d.Notifications) > 0 {
		outcome = "local_notify"
	}
	if d.Deny {
		outcome = "local_deny"
	}
	var fs []map[string]any
	for _, group := range []struct {
		findings []constraints.Finding
		action   string
	}{
		{d.Findings, "block"}, {d.Passed, "pass"}, {d.Notifications, "notify"},
	} {
		for _, f := range group.findings {
			fs = append(fs, map[string]any{
				"id": f.ID, "constraint": f.DisplayID, "constraint_uid": f.ConstraintUID, "kind": f.Kind,
				"result": f.Result, "action": group.action, "path": f.Path, "fingerprint": f.Fingerprint, "match": f.Match, "reason": f.Reason,
			})
		}
	}
	trace.Emit(trace.Record{SessionID: sid, Stage: trace.StageGateVerdict, Outcome: outcome,
		Detail: map[string]any{"source": traceSourceLocal, "kind": "constraint", "findings": fs}})
}

// LocalAck consumes a prompt that is an acknowledgement (`ack C-2 C-3
// exception <reason>`) of the session's constraints: it applies it, and
// renders its result line through c as a block, so the prompt reaches
// neither the model, the spool nor core. It reports true when it wrote that
// line. A prompt that only looks like one (constraints.LooksLikeAck: a
// malformed form, an over-long reason, an id the session does not have) is
// consumed the same way with a usage line; any other prompt is left to the
// normal path. The caller passes only prompts the developer typed.
//
// A panic inside it is logged; a prompt that looks like an acknowledgement
// is still consumed (its text must not reach the model), any other prompt
// takes the normal path.
func LocalAck(stdout io.Writer, logger *log.Logger, c OutputContract, scope constraints.Scope, prompt string, activity ...TraceActivity) (handled bool) {
	return localAckEvent(stdout, logger, c, scope, prompt, "", activity...)
}

func localAckEvent(stdout io.Writer, logger *log.Logger, c OutputContract, scope constraints.Scope, prompt, eventID string, activity ...TraceActivity) (handled bool) {
	sid := scope.SessionID
	if !localConstraintsOn() || sid == "" {
		return false
	}
	w := &countingWriter{w: stdout}
	defer func() {
		if r := recover(); r != nil {
			logger.Printf("local constraints: the acknowledgement panicked: %v\n%s", r, debug.Stack())
			switch {
			case w.n > 0:
				handled = true
			case constraints.LooksLikeAck(prompt):
				handled = writeAckLine(w, logger, c, sid, "failed", "", "OpenBox: the acknowledgement could not be processed; nothing was recorded or sent; try again", activity...)
			default:
				handled = false
			}
		}
	}()
	return localAck(w, logger, c, scope, prompt, eventID, activity...)
}

func localAck(stdout io.Writer, logger *log.Logger, c OutputContract, scope constraints.Scope, prompt, eventID string, activity ...TraceActivity) bool {
	sid := scope.SessionID
	if id, answer, ok := ParseAskReply(prompt); ok {
		constraints.SetLogger(logger)
		line, err := AnswerQuestionVia(scope, id, answer, constraints.AnsweredInChat, time.Now())
		if nc, ok := needsConfirmation(err); ok {
			line = requestConfirmation(logger, ConfirmRequest{Kind: ConfirmAsk, Scope: scope, Prompt: prompt}, nc)
		} else if err != nil {
			line = "OpenBox: " + err.Error() + "; nothing was recorded"
		}
		return writeAckLine(stdout, logger, c, sid, "ask", answer, line, activity...)
	}
	if id, form, reason, problem := constraints.ParseDriftReply(prompt); problem == "" || problem == constraints.DriftTooLong {
		constraints.SetLogger(logger)
		if problem == constraints.DriftTooLong {
			return writeAckLine(stdout, logger, c, sid, "drift", form, "OpenBox: keep the reply reason within 500 characters.", activity...)
		}
		state, err := constraints.Load(scope)
		if err != nil {
			return writeAckLine(stdout, logger, c, sid, "drift", form, "OpenBox: the drift answer could not be saved. Retry the reply.", activity...)
		}
		open := constraints.PendingDriftQuestions(state)
		answered := slices.ContainsFunc(state.Drift.Receipts, func(r constraints.DriftReceipt) bool { return !r.Closed() })
		if id == "" && len(open) == 0 && !answered {
			return writeAckLine(stdout, logger, c, sid, "drift", form, "OpenBox: no drift question is pending; nothing was recorded.", activity...)
		}
		redactor := decision.NewRedactor()
		reason = RedactText(redactor, reason)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		req := constraints.DriftReply{
			SessionID: sid, QuestionID: id, ExplicitID: id != "", GoalRevision: state.EffectiveGoal().Revision,
			EventID: eventID, Fingerprint: constraints.DriftReplyFingerprint(RedactText(redactor, prompt)),
			Form: form, Reason: reason,
		}
		result, err := applyDriftReply(ctx, scope, req)
		if err != nil {
			return writeAckLine(stdout, logger, c, sid, "drift", form, "OpenBox: the drift answer could not be saved. Retry the reply.", activity...)
		}
		if line, ok := driftNeedsConfirmation(logger, scope, prompt, req, result); ok {
			return writeAckLine(stdout, logger, c, sid, "drift", form, line, activity...)
		}
		if (result.Status == constraints.DriftApplied || result.Status == constraints.DriftAlreadyApplied) && result.Form != constraints.DriftAckDecline {
			result.Line += "; ask the agent to retry"
		}
		return writeAckLine(stdout, logger, c, sid, "drift", form, result.Line, activity...)
	}
	if kind, text, ok := constraints.ParseReuseAck(prompt); ok {
		constraints.SetLogger(logger)
		line, err := applyReuseAck(scope, kind, text)
		if nc, ok := needsConfirmation(err); ok {
			line = requestConfirmation(logger, ConfirmRequest{Kind: ConfirmReuse, Scope: scope, Prompt: prompt}, nc)
		}
		return writeAckLine(stdout, logger, c, sid, "reuse", kind, line, activity...)
	}
	ids, kind, reason, ok := constraints.ParseAck(prompt)
	if !ok {
		if constraints.LooksLikeAck(prompt) {
			return writeAckLine(stdout, logger, c, sid, "unparsed", "", constraints.AckUsage(prompt), activity...)
		}
		return false
	}
	constraints.SetLogger(logger)
	res, err := Acknowledge(scope, ids, kind, reason)
	text := res.Line
	nc, confirm := needsConfirmation(err)
	switch {
	case confirm:
		// Lasting: nothing was recorded; the developer confirms it outside
		// the chat.
		text = requestConfirmation(logger, ConfirmRequest{Kind: ConfirmAck, Scope: scope, Prompt: prompt}, nc)
	case errors.Is(err, constraints.ErrUnknownConstraint):
		// Consumed: a typo in an id must not send the reason to the model.
		text = "OpenBox: " + err.Error() + "; nothing was recorded or sent (`openbox session show` lists the ids)"
	case err != nil:
		// Still consumed: an ack the developer typed must not reach the
		// model just because it could not be stored.
		logger.Printf("local constraints: acknowledge: %v", err)
		text = "OpenBox: the acknowledgement could not be recorded (" + err.Error() + "); try again"
	}
	handled, written := writeAckResponse(stdout, logger, c, text, activity...)
	if !written {
		return handled
	}
	trace.Emit(trace.Record{SessionID: sid, Stage: trace.StageGateVerdict, Outcome: "local_ack",
		Detail: map[string]any{"source": traceSourceLocal, "ids": ids, "kind": kind,
			"latched": res.Latched, "suppressed": res.Suppressed, "overridden": res.Overridden,
			"refused": res.Refused, "not_pending": res.NotPending}})
	return true
}

// Acknowledge applies an acknowledgement with its reason redacted first:
// the one path both the prompt and `openbox session ack` take.
func Acknowledge(scope constraints.Scope, ids []string, kind, reason string) (constraints.AckResult, error) {
	return constraints.ApplyAck(scope, ids, kind, RedactText(decision.NewRedactor(), reason))
}

// AnswerQuestion records the developer's answer to an ask in the session
// and returns the line shown for it. continue lets the asked call through
// once when the agent retries it; stop keeps it denied; keep-asking lifts
// the once-per-file limit for the rule.
func AnswerQuestion(scope constraints.Scope, id, answer string, now time.Time, rationale ...constraints.DecisionRationale) (string, error) {
	return AnswerQuestionVia(scope, id, answer, "", now, rationale...)
}

// AnswerQuestionVia is AnswerQuestion, recording where the answer was given.
func AnswerQuestionVia(scope constraints.Scope, id, answer, via string, now time.Time, rationale ...constraints.DecisionRationale) (string, error) {
	var rec constraints.AskRecord
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		var err error
		rec, err = constraints.AnswerAskVia(s, id, answer, via, now, rationale...)
		return err
	}); err != nil {
		return "", err
	}
	if answer == AnswerContinue || answer == AnswerStop {
		usageanalytics.DecisionResolved()
	}
	subject := rec.Label
	if subject == "" {
		subject = "this question"
	}
	switch answer {
	case AnswerContinue:
		return fmt.Sprintf("OpenBox: %s answered continue; the agent may retry the call once (%s)", rec.ID, subject), nil
	case AnswerStop:
		return fmt.Sprintf("OpenBox: %s answered stop; the call stays blocked (%s)", rec.ID, subject), nil
	}
	return fmt.Sprintf("OpenBox: OpenBox will keep asking about %s in every file", subject), nil
}

// applyReuseAck applies a reuse answer under the session lock with its text
// redacted first, and returns the line for the developer. A lasting answer
// in a process that cannot confirm it returns the NeedsConfirmation error and
// writes nothing.
func applyReuseAck(scope constraints.Scope, kind, text string) (string, error) {
	reason := RedactText(decision.NewRedactor(), text)
	var line string
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		var err error
		line, err = constraints.ApplyReuseAck(s, kind, reason)
		return err
	}); err != nil {
		if _, ok := needsConfirmation(err); ok {
			return "", err
		}
		return "OpenBox: the acknowledgement could not be recorded (" + err.Error() + "); try again", nil
	}
	return line, nil
}

// driftNeedsConfirmation hands a drift answer that would make a lasting
// grant to the out-of-band confirmation and returns the line for it; ok is
// false for any other result.
func driftNeedsConfirmation(logger *log.Logger, scope constraints.Scope, prompt string, req constraints.DriftReply, result constraints.DriftResolution) (string, bool) {
	if result.Status != constraints.DriftNeedsConfirmation {
		return "", false
	}
	nc, _ := needsConfirmation(result.Err)
	return requestConfirmation(logger, ConfirmRequest{Kind: ConfirmDrift, Scope: scope, Prompt: prompt, Drift: []constraints.DriftReply{req}}, nc), true
}

// writeAckLine consumes the prompt with line as a block: the answer never
// reaches the model, the spool or core.
func writeAckLine(stdout io.Writer, logger *log.Logger, c OutputContract, sid, what, form, line string, activity ...TraceActivity) bool {
	handled, written := writeAckResponse(stdout, logger, c, line, activity...)
	if !written {
		return handled
	}
	trace.Emit(trace.Record{SessionID: sid, Stage: trace.StageGateVerdict, Outcome: "local_ack",
		Detail: map[string]any{"source": traceSourceLocal, "ack": what, "form": form}})
	return true
}

// recoveryDenyText is the deny for a session whose stored state was lost.
func recoveryDenyText(r *constraints.Recovery) string {
	where := ""
	if r.QuarantinedAs != "" {
		where = " (kept as " + r.QuarantinedAs + ")"
	}
	return "OpenBox blocked this call: this session's saved goal and constraints could not be read and were set aside" +
		where + ", so its constraints cannot be checked. The developer can review it with `openbox session show`, " +
		"restore the goal or constraints with `openbox session goal set` or `openbox session constraint add`, " +
		"then run `openbox session recover` to continue."
}

// writeAckResponse preserves output ownership while recording whether the
// complete acknowledgement reached the provider.
func writeAckResponse(stdout io.Writer, logger *log.Logger, c OutputContract, text string, activity ...TraceActivity) (handled, written bool) {
	application := ApplyResult{Refused: true, WriteState: "aborted"}
	defer func() {
		if len(activity) > 0 {
			activity[0].AppliedGovernance("consumed", "acknowledgement", application)
		}
	}()
	line, applied := c.Render(promptDecisionBlock, text, nil)
	if len(line) == 0 {
		application.WriteState = "empty"
		return false, false
	}
	n, err := stdout.Write(append(line, '\n'))
	application.WriteState, application.BytesExpected, application.BytesWritten = applicationWrite(len(line)+1, n, err)
	if err != nil {
		logger.Printf("local constraints: write acknowledge result: %v", err)
		return n > 0, false
	}
	application.Decision, application.Emitted = applied, true
	return true, true
}

func findingOccurrence(check string, p constraints.PendingFinding) constraints.CheckOccurrence {
	action, grade, coverage := "block", "proven", "complete"
	if p.Result == constraints.ResultUnavailable {
		action, grade, coverage = "ask", "unknown", "unavailable"
	}
	return constraints.CheckOccurrence{ID: p.OccurrenceID, Check: check, Rule: p.ConstraintUID,
		Action: action, Grade: grade, Coverage: coverage, Stage: "pre_tool", RuleVersion: strconv.Itoa(p.Revision)}
}

// emitDriftUnchecked records a change drift could not read as a silent
// note: unknown grade, a note action, unavailable coverage, its reason code
// as the rule.
func emitDriftUnchecked(provider, sid string, dr constraints.DriftResult) {
	id := dr.OccurrenceID
	if id == "" {
		id = constraints.NewCheckOccurrenceID()
	}
	constraints.EmitCheckOccurrence(constraints.CheckOccurrence{Provider: provider, SessionID: sid, ID: id, Check: constraints.LabelCheckDrift,
		Rule: dr.Unchecked, Action: "note", Grade: "unknown", Coverage: "unavailable", Stage: "pre_tool", RuleVersion: strconv.Itoa(dr.GoalRevision)})
}

func emitDriftOccurrence(provider, sid string, dr constraints.DriftResult, action string) {
	o := constraints.CheckOccurrence{Provider: provider, SessionID: sid, ID: dr.OccurrenceID, Check: constraints.LabelCheckDrift,
		Action: action, Grade: "proven", Coverage: "complete", Stage: "pre_tool", RuleVersion: strconv.Itoa(dr.GoalRevision)}
	for _, sg := range dr.Signals {
		o.Rule = sg.Kind
		constraints.EmitCheckOccurrence(o)
	}
	if dr.Unavailable {
		o.Rule, o.Grade, o.Coverage = constraints.SignalUnavailable, "unknown", "unavailable"
		constraints.EmitCheckOccurrence(o)
	}
}
