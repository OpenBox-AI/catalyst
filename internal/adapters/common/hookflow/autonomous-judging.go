package hookflow

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const (
	autonomousBudget  = 17 * time.Second
	autonomousReserve = 3 * time.Second
)

type adjudicationItem struct {
	rule  constraints.ActiveRule
	input lms.AdjudicationItem
}

// AutonomousJudgingActive keeps established rule actions in effect when the
// default is enabled but the desktop's local runtime has yet to be provisioned.
func AutonomousJudgingActive(provider string) bool {
	home, err := devconfig.Home()
	if err != nil {
		return false
	}
	enabled, source, _, err := settings.ResolveAutonomousJudging(store.Dir(home))
	if err != nil || !enabled {
		return false
	}
	return source != "default" || lms.ResolveActionJudge(provider).Checker.Reason == ""
}

func autonomousLocalGate(ctx context.Context, stdout io.Writer, logger *log.Logger, contract OutputContract, scope constraints.Scope, cwd, tool string, input json.RawMessage) LocalGateResult {
	activity := TraceActivityFrom(ctx).ForEvaluation(scope)
	deny := func(reason string) LocalGateResult {
		_, _ = writeAutonomousDeny(stdout, logger, contract, scope, activity, reason)
		return LocalGateResult{Handled: true}
	}
	effect := classifyCall(scope, cwd, tool, input)
	protected := effect.ProtectionChanges()
	home, _ := devconfig.Home()
	if bad, violation := constraints.SelfAckViolation(tool, input, cwd, home); bad {
		return deny(selfProtectionText(tool, violation))
	}
	if bad, violation := constraints.ProtectedChange(protected, home); bad {
		return deny(selfProtectionText(tool, violation))
	}
	if len(protected) > 0 {
		state, err := constraints.Load(scope)
		if err != nil || state.Recovery != nil {
			return deny(localGateFailedText)
		}
		if findings := constraints.CheckProtection(state, protected); len(findings) > 0 {
			return deny(constraints.ProtectionDenyText(findings))
		}
	}
	policy, err := devconfig.ResolveLocalConstraintsPolicy()
	if err != nil {
		return deny(localGateFailedText)
	}
	mode := "off"
	if policy.Enabled {
		mode = policy.Action
	}
	return LocalGateResult{autonomous: true, AlignmentPolicy: mode}
}

func writeAutonomousDeny(stdout io.Writer, logger *log.Logger, contract OutputContract, scope constraints.Scope, activity TraceActivity, reason string) (handled, written bool) {
	handled, written = localDenyWritten(stdout, logger, contract, scope.SessionID, reason, "autonomous_judging", nil, activity)
	if !handled || !written {
		panic(Fault{Cause: errors.New("could not deliver the autonomous rule denial")})
	}
	if w, ok := stdout.(*countingWriter); ok {
		stdout = w.w
	}
	if output, ok := stdout.(*sessionWarningOutput); ok {
		output.required = true
	}
	return handled, written
}

func autonomousPerCallGate(ctx context.Context, stdout io.Writer, logger *log.Logger, in PerCallInput) (result PerCallResult) {
	if in.Scope.SessionID == "" {
		return PerCallResult{}
	}
	if in.Activity.InvocationID == "" {
		in.Activity = TraceActivityFrom(ctx)
	}
	in.Activity = in.Activity.ForEvaluation(in.Scope)
	w := &countingWriter{w: stdout}
	deny := func(reason string) PerCallResult {
		handled, written := writeAutonomousDeny(w, logger, in.Contract, in.Scope, in.Activity, reason)
		return PerCallResult{Handled: handled, Decision: perCallBlock, preflightPhase: denialPhase(written)}
	}
	defer func() {
		if failure := recover(); failure != nil {
			if _, failClosed := failure.(Fault); failClosed {
				panic(failure)
			}
			logger.Print("autonomous judging could not complete")
			if w.n > 0 {
				panic(Fault{Cause: errors.New("autonomous judging failed after writing a response")})
			}
			result = deny("OpenBox denied the action because autonomous judging could not finish.")
		}
	}()
	// A provider without a pre-action contract never reaches this gate.
	in.Rules = nil
	if in.AutonomousRules != nil {
		var err error
		if in.ruleCheckout, in.Rules, err = in.AutonomousRules(); err != nil {
			return deny("OpenBox denied the action because its local rule files could not be evaluated.")
		}
	}
	if in.AlignmentPolicy != "off" && !in.Scope.RuleDecisionsOnly {
		if state, err := constraints.Load(in.Scope); err == nil && state.PendingExtraction != nil {
			// Use the last applied revision if the new goal is still pending.
			constraints.WaitApplied(ctx, in.Scope, state.PendingExtraction.ToRevision)
		}
	}
	f, ok := newPerCallFrame(in)
	if !ok {
		if s, err := constraints.Load(in.Scope); err != nil || s.Recovery != nil {
			return deny(localGateFailedText)
		}
		return PerCallResult{}
	}
	s := f.s
	if s.PendingExtraction != nil && in.AlignmentPolicy != "off" && !in.Scope.RuleDecisionsOnly {
		in.Activity.evaluatedLocally(VerdictNotChecked, "autonomous_judging", "New goal or rule extraction is still pending.")
	}
	if s.Recovery != nil {
		return deny(localGateFailedText)
	}
	attempt := constraints.NewAttempt(in.Tool, in.Input, in.Cwd, in.ToolUseID)
	effect := classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)
	effect.Changes = f.call.Changes
	if findings := constraints.CheckProtection(s, effect.ProtectionChanges()); len(findings) > 0 {
		return deny(constraints.ProtectionDenyText(findings))
	}
	if reason := f.operationHold(); reason != "" {
		result = deny(reason)
		result.Considered = f.operationGaps()
		return result
	}
	items, considered := autonomousItems(in, f, effect, attempt)
	for _, check := range considered {
		if check.Result == "not_checked" {
			in.Activity.evaluatedLocally(VerdictNotChecked, "autonomous_judging", check.Reason)
		}
	}
	result.Considered = considered
	trace.Emit(trace.Record{Provider: in.Scope.Provider, SessionID: in.Scope.SessionID, Stage: trace.StagePerCall,
		Outcome: "autonomous", Summary: in.Tool, Detail: map[string]any{"tool": in.Tool, "kind": f.kind, "considered": considered}})
	guard, _ := ctx.Value(personalApprovalKey{}).(*personalApproval)
	if guard != nil {
		guard.autonomous = true
	}
	basis, rules := constraints.DecisionBasis(s), ruleSnapshot(in.Rules)
	selection := lms.ActionJudgeSelection{}
	if len(items) > 0 {
		selection = lms.ResolveActionJudge(in.Scope.Provider)
	}
	current := func(st constraints.State) bool {
		home, err := devconfig.Home()
		if err != nil {
			return false
		}
		enabled, policy, err := settings.AutonomousPolicyCurrent(store.Dir(home))
		mode := "off"
		if policy.Enabled {
			mode = policy.Action
		}
		if err != nil || !enabled || mode != in.AlignmentPolicy || st.Recovery != nil || constraints.DecisionBasis(st) != basis ||
			(len(items) > 0 && lms.ResolveActionJudge(in.Scope.Provider) != selection) {
			return false
		}
		if in.AutonomousRules != nil {
			checkout, reloaded, err := in.AutonomousRules()
			if err != nil || checkout != in.ruleCheckout || ruleSnapshot(reloaded) != rules {
				return false
			}
		}
		return true
	}
	if len(items) == 0 {
		result.Decision, result.checkScope, result.finalCheck = perCallAllow, in.Scope, current
		return result
	}
	deadline := time.Now().Add(autonomousBudget)
	if hookDeadline, hasDeadline := ctx.Deadline(); hasDeadline && hookDeadline.Add(-autonomousReserve).Before(deadline) {
		deadline = hookDeadline.Add(-autonomousReserve)
	}
	checkCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var verdicts []lms.AdjudicationVerdict
	var scores []lms.ActionJudgeScore
	fallback := ""
	// The on-device judge reads the evidence whatever the content capture
	// setting says; only private evidence is withheld from it.
	judge := lms.NewActionJudge(selection, logger)
	switch {
	case in.Activity.ContentPrivate:
		fallback = "private evidence"
	case judge == nil:
		fallback = "checker unavailable"
	default:
		verdicts, scores, fallback = runAdjudicationAll(checkCtx, s, judge, attempt, f.action(), items)
	}
	if fallback == "" {
		if refreshed, err := constraints.Load(in.Scope); err != nil || !current(refreshed) {
			fallback = "rule, goal, or checker changed"
		}
	}
	rec := make([]adjudicationRecord, 0, len(items))
	for i, item := range items {
		v := lms.AdjudicationVerdict{Result: "flagged", Verdict: "DENY"}
		if fallback == "" {
			v = verdicts[i]
		}
		var score lms.ActionJudgeScore
		if i < len(scores) {
			score = scores[i]
		}
		if v.Verdict != "ALLOW" && item.input.Action == decide.ActionWarn {
			v.Verdict = "WARN"
		}
		rec = append(rec, adjudicationRecord{item: item, verdict: v, fallback: fallback, checker: selection, score: score})
	}
	for _, record := range rec {
		if record.verdict.Verdict == "DENY" {
			reason := "OpenBox's configured checker denied this action."
			if fallback != "" {
				reason = "OpenBox denied the action because autonomous judging could not reach a valid decision (" + fallback + ")."
			}
			result = deny(reason)
			result.Considered = considered
			for _, record := range rec {
				emitAdjudication(in.Activity, record.afterDispatch(result.preflightPhase))
			}
			return result
		}
	}
	if guard != nil {
		guard.resolved = map[string]string{}
		for _, record := range rec {
			if record.item.rule.Source == constraints.SourceRepo || record.item.rule.Source == constraints.SourcePersonal {
				guard.resolved[record.item.rule.UID] = record.item.rule.RevisionUID
			}
		}
	}
	// Changing a rule before dispatch cannot revive a stale authorization.
	result = PerCallResult{
		Decision: perCallAllow, Considered: considered, checkScope: in.Scope, finalCheck: current,
		autoInput: attempt.Fingerprint, autoCwd: in.Cwd, autoTool: in.Tool, autoToolUseID: in.ToolUseID,
		autonomous: rec, autoActivity: in.Activity,
	}
	var warnings []string
	for _, record := range rec {
		if record.verdict.Verdict != "WARN" {
			continue
		}
		reason := record.verdict.Reason
		if record.fallback != "" {
			reason = "OpenBox could not complete the check (" + record.fallback + ")."
		}
		warnings = append(warnings, "OpenBox warning for "+structuralLabel(record.item.rule.Label)+": "+reason)
	}
	if len(warnings) != 0 {
		result.Notification = strings.Join(warnings, "\n")
		result.warn("Autonomous judging returned a warning. See Decisions for details.")
	}
	return result
}

func autonomousItems(in PerCallInput, f perCallFrame, effect constraints.MCPEffect, attempt constraints.Attempt) ([]adjudicationItem, []Considered) {
	var items []adjudicationItem
	considered := f.operationGaps()
	notChecked := func(r constraints.ActiveRule, reason string) {
		considered = append(considered, Considered{RuleUID: r.UID, Label: structuralLabel(r.Label), Source: r.Source, Method: r.Method, Result: "not_checked", Reason: reason})
	}
	appendItem := func(rule constraints.ActiveRule, kind, evidence string) {
		action := "require_approval"
		if rule.Action == decide.ActionWarn || rule.Action == decide.ActionBlock {
			action = rule.Action
		}
		scope := rule.Source
		if scope == constraints.SourcePersonal {
			scope = "user"
		}
		items = append(items, adjudicationItem{rule, lms.AdjudicationItem{
			Criterion: TruncateBytes(redact(rule.Text), 1400), Scope: scope, Kind: kind,
			Action: action, Evidence: TruncateBytes(redact(evidence), 600),
		}})
	}
	if in.AlignmentPolicy != "off" && !in.Scope.RuleDecisionsOnly {
		typed := effect.Decide(f.s, attempt)
		for _, c := range f.s.AllConstraints() {
			for _, finding := range typed.Passed {
				if finding.ConstraintUID == c.UID && finding.Result == constraints.ResultUnavailable {
					notChecked(constraints.ActiveRule{UID: c.UID, Label: c.ID, Source: constraints.SourceSession, Method: constraints.MethodExact}, "An exact session rule could not inspect the proposed action.")
					break
				}
			}
			var evidence []string
			for _, finding := range typed.Findings {
				if finding.ConstraintUID == c.UID {
					evidence = append(evidence, finding.Kind+" "+finding.Path+" "+finding.Reason)
				}
			}
			if len(evidence) > 0 {
				action := decide.ActionBlock
				if c.Source == constraints.SourceExtracted && in.AlignmentPolicy == devconfig.LocalActionNotify {
					action = decide.ActionWarn
				}
				appendItem(constraints.ActiveRule{UID: c.UID, RevisionUID: strconv.Itoa(c.Revision), Label: c.ID,
					Text: c.Text, Source: constraints.SourceSession, Action: action}, "exact", strings.Join(evidence, "\n"))
			}
		}
	}
	for _, rule := range f.uncompiled {
		if rule.Source != constraints.SourceSession || in.AlignmentPolicy != "off" && !in.Scope.RuleDecisionsOnly {
			notChecked(rule, "A local rule has no ready check.")
		}
	}
	for _, rule := range f.apply {
		if rule.Action == decide.ActionAllow || rule.Source == constraints.SourceSession && (in.AlignmentPolicy == "off" || in.Scope.RuleDecisionsOnly) {
			continue
		}
		switch rule.Method {
		case constraints.MethodExact:
			verdict := f.evalExact(rule)
			if verdict.Err != nil {
				notChecked(rule, "An exact local rule could not inspect the proposed action.")
			} else {
				considered = append(considered, Considered{RuleUID: rule.UID, Label: structuralLabel(rule.Label), Source: rule.Source, Method: rule.Method, Result: verdict.Outcome()})
				if verdict.Outcome() == outcomeBreaks {
					appendItem(rule, "exact", "The deterministic check matched the proposed action.")
				}
			}
		case constraints.MethodJudged:
			if f.action() != "" {
				appendItem(rule, "contextual", addedLineEvidence(f, rule))
			}
		}
	}
	goal := f.s.EffectiveGoal()
	if action, ok := goalCheckAction(in, f.changing, goal); ok {
		observation := structuralGoalEvidence(in.Scope.Provider, f.s, effect.DriftChanges())
		appendItem(constraints.ActiveRule{UID: constraints.GoalItemID, RevisionUID: strconv.Itoa(goal.Revision), Label: "Goal alignment",
			Text: goal.Text, Source: constraints.SourceSession, Action: action}, "goal", observation)
		items[len(items)-1].input.NativeShellTool = f.goalShellTool()
	}
	return items, considered
}

// goalCheckAction is the one gate for judging an action against the session
// goal, shared by every pre-action path so they cannot disagree. The goal is
// judged only while drift checking is on, the alignment policy is not off,
// the session has an unfinished goal and the caller counts the action as
// goal-relevant (eligible). The check warns unless the developer set the
// policy to block.
func goalCheckAction(in PerCallInput, eligible bool, goal constraints.Goal) (action string, ok bool) {
	if !eligible || in.AlignmentPolicy == "off" || in.Scope.RuleDecisionsOnly || goal.Text == "" ||
		goal.Status == constraints.GoalComplete || goal.Status == constraints.GoalReleased {
		return "", false
	}
	if !constraints.LoadDriftConfig(in.Scope.Provider).On() {
		return "", false
	}
	if in.AlignmentPolicy == devconfig.LocalActionBlock {
		return decide.ActionBlock, true
	}
	return decide.ActionWarn, true
}

// alignmentPolicyMode is the drift mode the pre-action checks run under, as
// the autonomous gate resolves it: off when local checks are disabled,
// otherwise the configured action. A policy that cannot be read is treated
// as block, the strictest mode, as an unreadable mandate is.
func alignmentPolicyMode() string {
	policy, err := devconfig.ResolveLocalConstraintsPolicy()
	switch {
	case err != nil:
		return devconfig.LocalActionBlock
	case !policy.Enabled:
		return "off"
	}
	return policy.Action
}

// Why a judged item has no decision.
const (
	adjudicationTimedOut    = "checker timed out"
	adjudicationUnavailable = "checker unavailable"
	adjudicationInvalid     = "invalid checker response"
	adjudicationTooLarge    = "evidence too large"
	adjudicationUnscored    = "not scored before the deadline"
)

// adjudicationOutcome is one item's result. verdict is the judge's answer for
// the item, with an empty ID when the judge returned none. fallback says why
// the item has no decision, and is empty when the judge decided it.
type adjudicationOutcome struct {
	cut      bool
	verdict  lms.AdjudicationVerdict
	score    lms.ActionJudgeScore
	fallback string
}

// runAdjudication judges items for one attempt and reports each item's
// outcome. Items go out in requests bounded by count and encoded size; an item
// too large for a request on its own is not sent. A failed request, a failed
// score or the deadline leaves only the affected items without a decision:
// verdicts already returned are kept, and items not yet asked when the
// deadline passes are unscored. exchanges counts the scorer questions asked.
func runAdjudication(ctx context.Context, state constraints.State, judge lms.ActionJudge, attempt constraints.Attempt, action string, items []adjudicationItem) (outcomes []adjudicationOutcome, exchanges int) {
	ctx, closeJudge := lms.WithActionJudgeSession(ctx, judge)
	defer closeJudge()
	outcomes = make([]adjudicationOutcome, len(items))
	redacted := redact(action)
	action = TruncateBytes(redacted, 6000)
	cut := len(action) < len(redacted)
	inputs := make([]lms.AdjudicationItem, len(items))
	for i, item := range items {
		inputs[i] = item.input
	}
	batches, oversize := lms.AdjudicationBatches(action, inputs)
	for _, i := range oversize {
		outcomes[i].fallback = adjudicationTooLarge
	}
	for _, batch := range batches {
		if ctx.Err() != nil {
			for _, i := range batch {
				outcomes[i].fallback = adjudicationUnscored
			}
			continue
		}
		// A nonce gives an identical retry a new authorization token.
		req := lms.AdjudicationInput{
			Attempt: fmt.Sprintf("%x", sha256.Sum256([]byte(attempt.Fingerprint+constraints.NewUID()))),
			Action:  action,
		}
		for _, i := range batch {
			req.Items = append(req.Items, inputs[i])
		}
		response, err := judge.JudgeAction(ctx, constraints.LMSSession(state), req)
		exchanges += response.Exchanges
		for k, i := range batch {
			outcomes[i].cut = cut
			if k < len(response.Scores) {
				outcomes[i].score = response.Scores[k]
			}
		}
		if fallback := adjudicationRequestFailure(ctx, err, req, response); fallback != "" {
			for _, i := range batch {
				outcomes[i].fallback = fallback
			}
			continue
		}
		for k, i := range batch {
			outcomes[i].verdict = response.Verdicts[k]
			if k < len(response.Failures) && response.Failures[k] != nil {
				outcomes[i].fallback = adjudicationItemFailure(ctx, response.Failures[k])
			}
		}
	}
	return outcomes, exchanges
}

// adjudicationRequestFailure is why a whole request has no valid answer, or
// "" when every verdict it returned is valid for the request.
func adjudicationRequestFailure(ctx context.Context, err error, req lms.AdjudicationInput, response lms.ActionJudgment) string {
	if err != nil {
		if ctx.Err() != nil {
			return adjudicationTimedOut
		}
		var modelErr *lms.Error
		if errors.As(err, &modelErr) {
			switch modelErr.Code {
			case lms.CodeUnparseable, lms.CodeBadRequest:
				return adjudicationInvalid
			case lms.CodeTimeout:
				return adjudicationTimedOut
			}
		}
		return adjudicationUnavailable
	}
	if response.Attempt != req.Attempt || len(response.Verdicts) != len(req.Items) {
		return adjudicationInvalid
	}
	for i, verdict := range response.Verdicts {
		if verdict.ID != strconv.Itoa(i+1) ||
			verdict.Verdict != "ALLOW" && verdict.Verdict != "DENY" ||
			verdict.Result != "flagged" && verdict.Result != "compliant" ||
			req.Items[i].Kind == "exact" && verdict.Result != "flagged" ||
			verdict.Result == "compliant" && verdict.Verdict != "ALLOW" {
			return adjudicationInvalid
		}
	}
	return ""
}

// adjudicationItemFailure is why the judge could not score one item.
func adjudicationItemFailure(ctx context.Context, err error) string {
	if ctx.Err() != nil {
		return adjudicationUnscored
	}
	var modelErr *lms.Error
	if errors.As(err, &modelErr) {
		switch modelErr.Code {
		case lms.CodeUnparseable, lms.CodeBadRequest:
			return adjudicationInvalid
		case lms.CodeTimeout:
			return adjudicationTimedOut
		}
	}
	return adjudicationUnavailable
}

// runAdjudicationAll keeps the older autonomous path's contract: the verdicts
// stand only when every request returned a valid answer before the deadline,
// and otherwise one fallback voids them all. A score the judge could not make
// inside a valid answer keeps the judge's own fallback verdict, as before.
func runAdjudicationAll(ctx context.Context, state constraints.State, judge lms.ActionJudge, attempt constraints.Attempt, action string, items []adjudicationItem) (verdicts []lms.AdjudicationVerdict, scores []lms.ActionJudgeScore, fallback string) {
	outcomes, _ := runAdjudication(ctx, state, judge, attempt, action, items)
	for i, o := range outcomes {
		if o.score.Answer == "" {
			continue
		}
		if scores == nil {
			scores = make([]lms.ActionJudgeScore, len(items))
		}
		scores[i] = o.score
	}
	if ctx.Err() != nil {
		return nil, scores, adjudicationTimedOut
	}
	for _, o := range outcomes {
		if o.verdict.ID == "" {
			return nil, scores, o.fallback
		}
		verdicts = append(verdicts, o.verdict)
	}
	return verdicts, scores, ""
}

type adjudicationRecord struct {
	item      adjudicationItem
	verdict   lms.AdjudicationVerdict
	fallback  string
	checker   lms.ActionJudgeSelection
	score     lms.ActionJudgeScore
	prevented bool
}

func (r adjudicationRecord) afterDispatch(phase constraints.AttemptPhase) adjudicationRecord {
	r.prevented = r.verdict.Verdict == "DENY" && phase == constraints.AttemptRefused
	return r
}

func (r PerCallResult) invalidateAdjudication(reason string) {
	for i := range r.autonomous {
		r.autonomous[i].fallback = reason
		r.autonomous[i].verdict = lms.AdjudicationVerdict{Verdict: "DENY", Result: "flagged"}
	}
}

func emitAdjudication(activity TraceActivity, record adjudicationRecord) {
	rule := record.item.rule
	category := decisionRuleCategory(rule)
	if rule.UID == constraints.GoalItemID {
		category = "goal"
	}
	ref := activity.decisionFindingRef(category, rule.UID, rule.RevisionUID+":"+activity.InvocationID)
	if ref == "" {
		return
	}
	capture, err := devconfig.ResolveContentCaptureFor(activity.Provider)
	capture = err == nil && capture && !activity.ContentPrivate
	reason, label := trace.ContentField{State: "not_recorded"}, trace.ContentField{State: "not_recorded"}
	if capture {
		reason = trace.CaptureField(TruncateBytes(redact(record.verdict.Reason), 450), true, true)
		label = trace.CaptureField(TruncateBytes(redact(rule.Label), 250), true, true)
	}
	r := activity.Record(trace.Record{Stage: trace.StageDecisionFinding, Outcome: "autonomous_" + strings.ToLower(record.verdict.Verdict)})
	if record.prevented {
		r.Activity.Execution = "prevented"
	}
	r.Activity.Content = map[string]trace.ContentAvailability{"reason": reason.Availability(), "label": label.Availability()}
	r.Detail = map[string]any{
		"finding_ref": ref, "category": category, "rule_id": structuralLabel(rule.UID), "mode": "autonomous",
		"rule_scope": record.item.input.Scope, "configured_action": record.item.input.Action, "fallback_reason": record.fallback,
		"checker_adapter": record.checker.Adapter, "checker_provider": record.checker.Checker.Provider,
		"checker_model": TruncateBytes(redact(record.checker.Checker.Model), 128), "checker_effort": TruncateBytes(redact(record.checker.Checker.Effort), 128),
		"result": record.verdict.Result, "content": map[string]trace.ContentField{"reason": reason, "label": label},
	}
	if capture && record.score.Answer != "" {
		r.Detail["checker_raw_answer"] = record.score.Answer
		r.Detail["checker_probabilities"] = record.score.Probabilities
		r.Detail["checker_round_trip_ms"] = record.score.RoundTripMS
	}
	trace.Emit(r)
}
