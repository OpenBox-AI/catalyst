package hookflow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const (
	catalystAllow       = "ALLOW"
	catalystDeny        = "DENY"
	withheldCheckReason = "Jev skipped this check because the evidence was withheld."
)

// nothingToReport is the recorded reason of an allowed action that no check
// has anything to say about. The agent does not get it.
const nothingToReport = "No check denied the action."

// CatalystActionCheck describes one pre-action finding or an empty group.
type CatalystActionCheck struct {
	Group    string `json:"group"`
	RuleUID  string `json:"rule_uid,omitempty"`
	Method   string `json:"method"`
	Verdict  string `json:"verdict"`
	Reason   string `json:"reason"`
	Fallback bool   `json:"fallback,omitempty"`
	Advisory bool   `json:"advisory,omitempty"`
	Skipped  bool   `json:"skipped,omitempty"`
	// A fixed runtime diagnosis safe to show even when capture is disabled.
	privateReason string
	lookup        lookupFailure
	observation   lms.JudgeObservation
	// scored is set when the judge returned a decision for this check.
	scored bool
	// final marks a hard block no chat answer can release: the session
	// state could not be read, so no answer can be recorded, or the
	// developer already declined the action.
	final bool
	// quiet marks a finding the trace and the Timeline keep but the agent is
	// not told: a judged answer that gives it nothing to act on.
	quiet bool
	// An unresolved security answer is recorded even when no notice is delivered.
	securityGap bool
	// unevaluated marks an exact check that could not evaluate the action.
	unevaluated bool
	// asks marks a match of an exact rule whose owner chose to be asked. It is
	// also set for Block, which is decided before advice either way.
	asks bool
	// verifiedEffect marks an explicit restriction checked against a
	// known operation. A model verdict or a failed check cannot set it.
	verifiedEffect bool
	// proven is the critical effect that the same check established, if any.
	// An edit outside the only permitted file has none.
	proven *alwaysAskItem
	// selfUnread marks a self-protection refusal of a program that could not
	// be read (constraints.Violation.Unread).
	selfUnread bool
	// publishes marks a rule that could be checked after the command's edits,
	// if the command did not also commit or push them.
	publishes bool
	// next is the correction that a security warning gives the agent. Empty
	// keeps the notice as it is.
	next string
	// probation marks every row of a rule in probation (settleProbation):
	// the agent hears nothing of it, and it binds nothing. wouldStop is set
	// when that rule, enforced, would have held or denied the action.
	probation, wouldStop bool
	// namesEffect marks a chat rule that holds the action because its own
	// words name the action's critical effect (holdNamedEffect).
	namesEffect bool
}

// basisMethod is the method that an answer to this finding is bound to. The
// hold of a rule that names the effect does not depend on the judge.
func (c CatalystActionCheck) basisMethod() string {
	if c.namesEffect {
		return "names_effect"
	}
	return c.Method
}

type CatalystActionEvaluation struct {
	transfer               *checkinput.TransferReviewDetails
	sessionBasis           string
	ReminderHold           []constraints.RuleReminder
	reminderTurn           time.Time
	Verdict, Reason, Basis string
	// approval is what a developer's answer is bound to
	// (constraints.ApprovalBasis). It leaves out what changes while the goal,
	// the rules and the findings stay the same.
	approval       string
	Checks         []CatalystActionCheck
	NonOverridable bool
	lookup         lookupFailure
	current        func(context.Context) bool
	describe       bool
	checkout       string
	// goal and ruleText (by group and rule) are what a correction reminds the
	// agent of.
	goal     string
	ruleText map[string]string
	// question, questionReason and same are the routed question's sentence,
	// the part of it that says why, and its action (holdRoute). All are empty
	// when the hold is not routed.
	question, questionReason, same string
	// critical is the effect that requires the developer to release a
	// chat rule hold. corrects marks a chat rule's correction that
	// is due, and waits a critical action that comes before the latest
	// prompt was read (settleChatRules).
	critical        *alwaysAskItem
	corrects, waits bool

	facts []catalystFact
	// Only the goal judge may describe a verified whole-file patch as a write.
	goalReplacement bool
	goalObservation string
	// timeouts is each repository and personal rule's on_timeout, by rule.
	timeouts map[string]string
	// judging summarizes the judge stage, when any item was judged.
	judging *catalystJudging
	// revisions is each checked rule's and the goal's revision, by group and
	// rule, for the trace.
	revisions map[string]string
	// checkRevisions is each checked authored rule's compiled check
	// (RuleCheckRevision), and probation the rules in probation, by group and
	// rule.
	checkRevisions map[string]string
	probation      map[string]bool
	// pathScopes counts the rules whose own paths were compared with the
	// action and those they would leave out, when that use of them is on.
	pathScopes *[2]int
	// actionDigest is the session-keyed digest of the action
	// (constraints.SessionActionDigest), "" when none could be made.
	actionDigest string
	// plainAction is the same without the parts of the input that only
	// describe the action.
	plainAction string
	// steps are the types of this action for the action history. stepsStarted
	// is when it was judged, and stepsGoal the goal revision it was judged
	// against. They are empty while that history is off.
	steps        []constraints.ActionType
	stepsStarted time.Time
	stepsGoal    int
	// call is the action for the session history, and keepCall reports that
	// the session keeps its calls or one of these rules reads them.
	call     perCallFrame
	keepCall bool
}

// catalystJudging is the judge stage of one action, as the trace records it:
// the judged items that applied, those the judge decided, the scorer
// questions asked, and how long the stage took.
type catalystJudging struct {
	Items      int   `json:"items"`
	Scored     int   `json:"scored"`
	Exchanges  int   `json:"exchanges"`
	DurationMS int64 `json:"duration_ms"`
	// AskedInTime counts the items put to the judge before its time ran out,
	// and ViolatedAt is the place in the asking order, from 1, of each item
	// that it found broken. The rules in probation come after all others.
	AskedInTime int   `json:"asked_in_time"`
	ViolatedAt  []int `json:"violated_at,omitempty"`
	// placed counts the items of the passes before this one.
	placed int
}

// judgedResult is what one judged check found.
type judgedResult int

const (
	judgedCompliant judgedResult = iota
	judgedViolating
	// judgedInsufficient: the checker answered but could not decide.
	judgedInsufficient
	// judgedNotChecked: the check timed out, was unavailable, invalid,
	// unscored, or its evidence was withheld.
	judgedNotChecked
)

// Current revalidates the input revisions before dispatch or approval.
func (e CatalystActionEvaluation) Current() bool {
	return e.current != nil && e.current(context.Background())
}

func (e *CatalystActionEvaluation) add(group, uid, method, verdict, reason string) {
	e.Checks = append(e.Checks, CatalystActionCheck{Group: group, RuleUID: uid, Method: method, Verdict: verdict, Reason: reason})
}

func (e *CatalystActionEvaluation) protect(group, reason string) {
	e.NonOverridable = true
	e.add(group, "", "protection", catalystDeny, reason)
}

// protectFinal is protect for a hard block no chat answer can release.
func (e *CatalystActionEvaluation) protectFinal(group, reason string) {
	e.protect(group, reason)
	e.Checks[len(e.Checks)-1].final = true
}

func (c CatalystActionCheck) gapNotice() (AgentNotice, bool) {
	if c.Method == "extraction" && c.Fallback && c.Verdict == catalystAllow {
		return extractionGap(c.Reason), true
	}
	code := ""
	switch {
	case (c.Method == "scope" || c.Method == "transfer") && c.unevaluated:
		code = "operation_unverified"
	case c.Skipped:
		code = "evidence_withheld"
	case c.Fallback && (c.scored || c.quiet && !c.probation && !c.securityGap):
		code = "judge_undecided"
	case c.Fallback || c.unevaluated:
		code = "judge_unavailable"
	default:
		return AgentNotice{}, false
	}
	source, ref := "rule", "rule-check-unavailable"
	switch c.Group {
	case "security":
		source, ref = "security", "safety-unavailable"
	case "goal":
		source, ref = "goal", "goal-drift"
	}
	return AgentNotice{Kind: NoticeGap, Source: source, Ref: ref, Reason: c.Reason, ReasonCode: code}, true
}

func (e *CatalystActionEvaluation) finish(activity TraceActivity) {
	var denials, warnings, fallbacks []string
	var notices []AgentNotice
	skipped, quiet := false, false
	personal := devconfig.Standalone()
	for _, c := range e.Checks {
		if gap, ok := c.gapNotice(); ok {
			if c.securityGap {
				quiet = true
				activity.recordSecurityGap(gap)
				continue
			}
			notices = append(notices, gap)
			if personal && c.Verdict != catalystDeny {
				// Coverage belongs in the local evidence even when another
				// independent check denies this action.
				continue
			}
		} else if c.Advisory && !c.quiet && !c.probation {
			notice := AgentNotice{Kind: NoticeFinding, Reason: c.Reason}
			if c.next != "" {
				notice = findingNotice("security", cmp.Or(c.RuleUID, "security"), "this action", c.Reason, c.next)
			}
			notices = append(notices, notice)
		}
		if c.probation {
			// A rule in probation says nothing to the agent: the action's
			// verdict and reason are those of the same call without it.
			continue
		}
		skipped = skipped || c.Skipped
		quiet = quiet || c.quiet
		if c.Verdict == catalystDeny && !slices.Contains(denials, c.Reason) {
			denials = append(denials, c.Reason)
		}
		if c.quiet {
			continue
		}
		if c.Advisory {
			warning := c.Reason
			if c.next != "" {
				warning += " Next: " + c.next
			}
			warnings = append(warnings, warning)
		}
		if c.Fallback && !c.Advisory && c.Verdict != catalystDeny && !slices.Contains(fallbacks, c.Reason) {
			fallbacks = append(fallbacks, c.Reason)
		}
	}
	for _, group := range []string{"goal", constraints.SourceSession, constraints.SourceRepo, constraints.SourcePersonal} {
		if !slices.ContainsFunc(e.Checks, func(c CatalystActionCheck) bool { return c.Group == group && !c.probation }) {
			reason := "No active " + group + " rules apply."
			if group == "goal" {
				reason = "No active session goal is available."
			}
			e.add(group, "", "scope", catalystAllow, reason)
		}
	}
	e.Verdict, e.Reason = catalystAllow, "The action passed the applicable rule, goal, and security checks."
	if len(fallbacks) > 0 || skipped || quiet {
		e.Reason = nothingToReport
	}
	if len(warnings) > 0 {
		e.Reason = strings.Join(warnings, " ")
	}
	if len(denials) > 0 {
		e.Verdict, e.Reason = catalystDeny, strings.Join(denials, " ")
	}
	if skipped {
		e.Reason += " Evidence was withheld from one or more checks."
	}
	if len(fallbacks) > 0 {
		e.Reason += " " + strings.Join(fallbacks, " ")
		if e.Verdict == catalystDeny {
			e.Reason += " The independent denial still applies."
		}
	}
	text := activity.DeliverAgentNotices(notices...)
	if personal && e.Verdict == catalystAllow {
		e.Reason = strings.ReplaceAll(text, "\n\n", " ")
		if e.Reason == "" {
			e.Reason = nothingToReport
		}
	}
}

// EvaluateCatalystAction checks the action once against each independent source.
// The caller supplies the native security pass and owns the single provider response.
func EvaluateCatalystAction(ctx context.Context, logger *log.Logger, in PerCallInput, security RuntimeATRDecision) CatalystActionEvaluation {
	var result CatalystActionEvaluation
	securityVerdict := string(security.Final)
	securityReason := security.Reason
	switch securityVerdict {
	case catalystAllow:
		if securityReason == "" {
			securityReason = "Runtime security allowed the action."
			if security.Source == "jev_no_decision" {
				securityReason = "Jev could not resolve the ATR finding. The security check defaults to ALLOW."
			}
		}
	case catalystDeny:
		if securityReason == "" {
			securityReason = "Runtime security denied the action."
		}
	default:
		securityVerdict, securityReason = catalystDeny, "The runtime security check did not return a verdict."
		security.NonOverridable = true
	}
	result.NonOverridable = security.NonOverridable
	if len(security.checks) > 0 {
		result.Checks = append(result.Checks, security.checks...)
	} else {
		result.add("security", security.DecidingRule, "runtime", securityVerdict, securityReason)
		result.Checks[0].Fallback = security.Source == "jev_no_decision"
	}
	if in.Activity.InvocationID == "" {
		private := in.Activity.ContentPrivate
		in.Activity = TraceActivityFrom(ctx)
		in.Activity.ContentPrivate = private || in.Activity.ContentPrivate
	}
	// The on-device judge always reads the action's content, and check reasons
	// may describe it. Only a private activity (a secret or personal-data
	// match, a private turn or an excluded session) withholds it. The content
	// capture setting governs what leaves the machine and what the local
	// trace keeps, never this evaluation.
	result.describe = !in.Activity.ContentPrivate
	result.checkout = in.Scope.Checkout
	var reads ruleReadBudget
	if in.AutonomousRules != nil {
		var rulesErr error
		in.ruleCheckout, in.Rules, rulesErr = reads.load(ctx, in.AutonomousRules)
		if rulesErr != nil {
			in.Rules = nil
			result.lookup = lookupCause(rulesErr)
			for _, group := range []string{constraints.SourceRepo, constraints.SourcePersonal} {
				result.protect(group, result.lookup.reason())
				result.Checks[len(result.Checks)-1].lookup = result.lookup
			}
		}
	}
	result.timeouts = map[string]string{}
	for _, r := range in.Rules {
		result.timeouts[ruleSource(r.ScopeType)+"\x00"+r.RuleUID] = r.OnTimeout
	}
	state, err := constraints.Load(in.Scope)
	var unread []constraints.ActiveRule
	reading := false
	if err == nil && state.PendingExtraction != nil {
		budget := constraints.WaitAppliedBound
		if deadline, ok := ctx.Deadline(); ok && in.Scope.Provider == lms.Codex {
			// Share the remaining hook time with evaluation of the newly
			// applied rules and leave the normal dispatch reserve intact.
			budget = min(autonomousBudget, (time.Until(deadline)-autonomousReserve)/2)
		}
		waitForExtraction(ctx, in.Scope, state.PendingExtraction.ToRevision, budget)
		state, err = constraints.Load(in.Scope)
		if err == nil && state.PendingExtraction != nil {
			reading = !constraints.ExtractionFailed(state)
			unread = result.extractionFallback(logger, in.Scope, &state)
		}
	}
	if err != nil || state.Recovery != nil {
		result.protectFinal(constraints.SourceSession, "The session rules could not be verified.")
		result.protectFinal("goal", "The session goal could not be verified.")
	}
	in.CheckReads, in.Reservation.autonomous = true, true
	effect := classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)
	frame := perCallFrameForState(in, state, perCallChangeForEffect(in.Cwd, in.Tool, in.Input, effect))
	result.bindOperation(in, frame.shape.MCP)
	effect.Changes = frame.call.Changes
	home, _ := devconfig.Home()
	if bad, v := selfProtectionViolation(in.Tool, in.Input, in.Cwd, home); bad {
		result.protect("security", selfProtectionText(in.Tool, v))
		result.Checks[len(result.Checks)-1].selfUnread = v.Unread
	} else if bad, v := constraints.ProtectedChange(effect.ProtectionChanges(), home); bad {
		result.protect("security", selfProtectionText(in.Tool, v))
	}
	if findings := effect.CheckProtection(state); len(findings) > 0 {
		result.protect("security", constraints.ProtectionDenyText(findings))
	}
	attempt := constraints.NewAttempt(in.Tool, in.Input, in.Cwd, in.ToolUseID)
	inspection := catalystInspectionEvidence(frame, in)

	legacyAction := constraints.DriftResult{
		ActionKey:    constraints.CallActionKey(in.Tool, effect.DriftChanges(), attempt),
		GoalRevision: state.EffectiveGoal().Revision,
	}
	if constraints.DriftDeclined(state, legacyAction) {
		result.protectFinal("goal", "The developer previously declined this exact action for the current goal.")
	}
	// The developer's No in chat binds the action, whatever words describe it.
	chatAction := catalystChatAction(in.Tool, in.Cwd, in.Input)
	if constraints.CatalystDeclined(state, chatAction) {
		result.protectFinal("goal", "The developer declined this exact action in chat.")
	}
	result.legacySessionRules(state, effect, attempt)
	rules := append(catalystActiveRules(in, state, frame), unread...)
	result.recordRevisions(state, rules)
	result.call, result.keepCall = frame, state.Calls.Recording() || rulesReadHistory(rules)
	command := nativeShellCommand(in)
	baseShape, readPaths := result.ruleShapeWithCommand(ctx, frame, in, rules, command)
	// The rules in probation are judged after the others, apart from them, and
	// never decide the verdict or what it is bound to (Basis, current).
	var judged, probationJudged []adjudicationItem
	classes := newCatalystClasses(in, state)
	classes.evidence = &security
	if security.reading != nil {
		reach := requestedReach(security.reading)
		security.reach = &reach
	}
	var due []constraints.RuleReminder
	var delivered []string
	var observations []ruleOpportunity
	late := &lateChecks{in: in, frame: frame}
	result.checkOwed(ctx, late, state, rules)
	fileChange := in.claimReminders && reminderFileChange(in, effect.Changes)
	for _, rule := range rules {
		group := rule.Source
		if group != constraints.SourceSession && group != constraints.SourcePersonal && group != constraints.SourceRepo {
			continue
		}
		// A rule awaiting compilation has its natural-language instruction
		// checked by Jev, whatever an earlier compile classified it as.
		uncompiled := rule.Method == constraints.MethodUncompiled
		var class catalystClass
		if rule.Method == constraints.MethodJudged {
			class = classes.of(rule)

		}
		if uncompiled {
			rule.Method = constraints.MethodJudged
		}
		selection := frame.selectAction(rule, baseShape, len(readPaths) > 0, inspection)
		if selection.State == constraints.SelectionUnknown || rule.Selector != nil && selection.State == constraints.SelectionMismatch {
			verdict := catalystAllow
			if selection.State == constraints.SelectionUnknown && breakDecision(rule.Action) != perCallAllow {
				verdict = catalystDeny
			}
			result.add(group, rule.UID, "scope", verdict, ruleReason(rule, "Operation scope: "+selection.Reason+"."))
			if selection.State == constraints.SelectionUnknown {
				check := &result.Checks[len(result.Checks)-1]
				check.unevaluated = true
				check.Advisory = rule.Action == decide.ActionWarn
				check.privateReason = "The operation identity could not be verified."
				if verdict == catalystDeny && !rule.Probation() {
					check.final = true
					result.NonOverridable = true
				}
			}
			continue
		}
		if typedTransfer(rule) {
			result.checkTransfer(in, frame, rule)
			continue
		}
		if fileChange && !rule.Probation() && class.moment == "first_change" && !reminderWasTold(state.Run.RemindersTold, in.ReminderTurnID, rule.UID) {
			owner := in.ruleCheckout
			if owner == "" {
				owner = in.Scope.Checkout
			}
			// Deliver the turn notice here. Only matching actions below create a receipt.
			ref := constraints.ObligationRef(state, rule, owner, "reminder")
			identity, _ := ctx.Value(toolIdentity{}).(toolIdentity)
			if identity.agent == "" && ref != "" && slices.Contains(state.Run.RemindersTold, earlyReceipt(in.ReminderTurnID, ref)) {
				delivered = append(delivered, ref)
			} else {
				due = append(due, constraints.RuleReminder{Ref: ref, UID: rule.UID, Label: rule.Label, Text: rule.Text, Moment: class.moment})
			}
		}
		if selection.State == constraints.SelectionMismatch {
			result.add(group, rule.UID, "scope", catalystAllow, "The action falls outside this rule's configured scope.")
			continue
		}
		if in.claimReminders && !rule.Probation() && state.Recovery == nil &&
			(class.class == ruleclass.Workflow || classes.skip(rule, class, frame, inspection) == "") {
			mode := "enforced"
			if class.class == ruleclass.Workflow {
				mode = "reminder"
			}
			// Keep the compiled method in the version identity.
			tracked := rule
			if uncompiled {
				tracked.Method = constraints.MethodUncompiled
			}
			if handoffActionApplies(tracked, class, baseShape, state.EffectiveGoal(), fileChange, provablyReads(frame, inspection)) {
				owner := in.ruleCheckout
				if owner == "" {
					owner = in.Scope.Checkout
				}
				trigger := "proposed"
				if class.commandTriggered() || rule.Selector != nil {
					trigger = "command"
				}
				if tracked.Method != constraints.MethodExact && tracked.Action != "allow" {
					observations = append(observations, ruleOpportunity{tracked, owner, mode, trigger, constraints.TextHash(in.ToolUseID)})
				}
			}
		}

		if rule.Method == constraints.MethodExact {
			checked := frame.evalExact(rule)
			verdict, reason := catalystAllow, "The CEL rule did not match."
			if checked.Err != nil && late.deferRule(ctx, rule, checked.Err) {
				checked.Err, reason = nil, lateCheckReason
			} else if checked.Breaks && repairsOwed(state, frame, rule) {
				checked.Breaks, reason = false, "The action changes only files that an earlier command left breaking this rule."
			} else if checked.Err != nil {
				verdict, reason = catalystDeny, "The CEL check could not evaluate the action."
				if slices.ContainsFunc([]error{celcheck.ErrHistoryGap, celcheck.ErrHistoryRunning, celcheck.ErrCostLimit}, func(e error) bool { return errors.Is(checked.Err, e) }) {
					reason = "The CEL check could not evaluate the action: " + checked.Err.Error() + "."
				} else if slices.Contains(late.publishOnly, rule.UID) {
					reason += " It can check the changed files, but only before they are committed or pushed. Commit or push in a second command."
				}
			} else if checked.Breaks {
				verdict, reason = catalystDeny, "This action breaks the rule."
				if checked.OnlyFailed {
					reason = "An earlier action that this rule asks for failed, so it does not count. Repair it and run it again until it succeeds."
				}
			}
			// A warn rule's match never holds the action: it proceeds with a
			// visible warning that names the rule, as a judged warn rule's
			// does (judgedHolds). A check that could not evaluate still holds,
			// because it cannot rule the action out.
			warned := checked.Err == nil && checked.Breaks && rule.Action == decide.ActionWarn
			if warned {
				verdict = catalystAllow
				reason = catalystRuleWarning(rule, result.denialDetail(reason+" The action proceeds with this warning.", rule.Text, actionFile(frame)))
			} else if verdict == catalystDeny {
				reason = ruleReason(rule, result.denialDetail(reason, rule.Text, actionFile(frame)))
			} else {
				reason = ruleReason(rule, reason)
			}
			result.add(group, rule.UID, "cel", verdict, reason)
			result.Checks[len(result.Checks)-1].unevaluated = checked.Err != nil
			result.Checks[len(result.Checks)-1].publishes = checked.Err != nil && slices.Contains(late.publishOnly, rule.UID)
			result.Checks[len(result.Checks)-1].Advisory = warned
			result.Checks[len(result.Checks)-1].asks = verdict == catalystDeny && checked.Breaks && checked.Err == nil && !rule.Probation() && asksOnViolation(rule)
			// An explicit block requires the protected release route. An
			// advisory probation finding must not harden an unrelated Ask.
			if verdict == catalystDeny && rule.Action == decide.ActionBlock && !rule.Probation() {
				result.NonOverridable = true
			}
		} else {
			runStateNote := ""
			if !uncompiled {
				if reason := classes.skip(rule, class, frame, inspection); reason != "" {
					result.add(group, rule.UID, "class", catalystAllow, ruleReason(rule, reason))
					continue
				}
				if class.commandTriggered() {
					runStateNote = classes.runStateWrite(frame)
				}
			}
			if !uncompiled && runStateNote == "" && result.checkMutationDuty(in, frame, rule, classes, inspection) {
				continue
			}
			if !uncompiled && runStateNote == "" && (class.about != nil || dependencyDuty.MatchString(strings.TrimSpace(rule.Text))) && result.checkContent(in, frame, rule) {
				continue
			}
			if runStateNote == "" && result.checkExplicitEffect(ctx, in, frame, rule, classes, inspection) {
				result.Checks[len(result.Checks)-1].verifiedEffect = true
				continue
			}
			if result.checkLocalRule(ctx, in, frame, rule, inspection, command, readPaths) {
				continue
			}
			evidence := inspection
			if evidence == "" {
				evidence = addedLineEvidence(frame, rule)
			}
			if evidence == "" && runStateNote == "" {
				evidence = result.ruleContext(ctx, in, frame, rule, classes.evidence)
			}
			if runStateNote != "" {
				evidence = strings.TrimSpace(runStateNote + "\n" + evidence)
			}
			item := catalystJudgeItem(class.judged(rule), "contextual", evidence)
			if rule.Probation() {
				probationJudged = append(probationJudged, item)
				continue
			}
			judged = append(judged, item)
		}
	}
	result.facts = append(result.facts, classes.facts...)
	if security.inspectionFact != nil {
		result.facts = append(result.facts, *security.inspectionFact)
	}
	if classes.scopes.paths != devconfig.ScopePathsOff {
		result.pathScopes = &[2]int{classes.pathRules, classes.pathExcluded}
	}
	if err := updateOpportunities(ctx, in.Scope, state, observations, delivered, nil); err != nil {
		logger.Printf("could not record applicable rules: %v", err)
	}
	// A reminder defers the action before judging. Deterministic denials
	// retain their own reason, including native security and exact rules.
	if len(due) > 0 && securityVerdict == catalystAllow && !slices.ContainsFunc(result.Checks, func(c CatalystActionCheck) bool { return c.Verdict == catalystDeny }) {
		claimed, err := claimFirstChange(ctx, in.Scope, state.Run.StartedAt, in.ReminderTurnID, due)
		if err != nil {
			logger.Printf("first-change reminder could not be recorded: %v", err)
		} else if len(claimed) > 0 {
			result.ReminderHold = claimed
			result.reminderTurn = state.Run.StartedAt
			return result
		}
	}
	policyResolved := in.AlignmentPolicy == ""
	if policyResolved {
		in.AlignmentPolicy = alignmentPolicyMode()
	}
	// The goal skips only native reads, searches, fetches and read-only shell
	// commands. A sub-agent prompt or an unfamiliar tool is none of these, so
	// it is judged too.
	goalEligible := frame.changing || inspection == "" && frame.kind != constraints.CallFetch
	var adviceRule constraints.ActiveRule
	var advice string
	if action, ok := goalCheckAction(in, goalEligible, state.EffectiveGoal()); ok {
		// The goal warns under the default policy and holds only a decisive
		// conflict under block (judgedHolds).
		rule := constraints.ActiveRule{Source: "goal", UID: constraints.GoalItemID, Label: "Goal alignment", Text: state.EffectiveGoal().Text, Action: action}
		if state.PendingExtraction != nil {
			result.add("goal", rule.UID, "scope", catalystAllow, "The last applied goal awaits the current prompt's extraction.")
		} else if decided, note := result.goalIntent(ctx, in, frame, state, &security, rule); !decided {
			adviceRule, advice = rule, note
			evidence := strings.TrimSpace(inspection + "\n" + structuralGoalEvidence(in.Scope.Provider, state, effect.DriftChanges()))
			if extra := security.goalObservation(); extra != "" {
				evidence = strings.TrimSpace(evidence + "\n" + extra)
			}
			if result.goalObservation != "" {
				evidence = strings.TrimSpace(evidence + "\n" + result.goalObservation)
			} else if note != "" && (frame.goalShellTool() != "" || !reportGoal.MatchString(strings.TrimSpace(rule.Text))) {
				// A verified change outside a named file is observable.
				// Keep the question and interpretations of report requests
				// out of the evidence sent to the goal judge.
				note = strings.TrimSuffix(note, fileScopeQuestion)
				evidence = strings.TrimSpace(evidence + "\n" + note)
			}
			item := catalystJudgeItem(rule, "goal", evidence)
			item.input.NativeShellTool = frame.goalShellTool()
			item.input.WholeFileReplacement = result.goalReplacement
			judged = append(judged, item)
		}
	}
	selection := lms.ResolveActionJudge(in.Scope.Provider)
	// The security result names the action's critical effect, whose words help
	// to order the questions. Every item is still asked.
	result.judgeItems(ctx, logger, in, frame, attempt, judged, probationJudged, selection, security)
	if advice != "" {
		result.remindGoal(adviceRule, advice, actionFile(frame))
	}
	result.checkSequences(ctx, in, state, err == nil, frame.changing, security)
	basis, ruleBasis := constraints.DecisionBasis(state), ruleSnapshot(in.Rules)
	result.sessionBasis = basis
	result.Basis = constraints.TextHash(strings.Join([]string{basis, in.ruleCheckout, ruleBasis, string(security.Final), security.Source, security.DecidingRule, strings.Join(security.RuleIDs, ",")}, "\x00"))
	result.approval = constraints.TextHash(fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%t\x00%#v", constraints.ApprovalBasis(state), in.ruleCheckout, ruleBasis,
		security.Final, security.Source, security.DecidingRule, strings.Join(security.RuleIDs, ","), result.lookup, result.describe, classes.scopes))
	if result.lookup != "" {
		result.Basis = constraints.TextHash(result.Basis + "\x00" + string(result.lookup))
	}
	if len(judged) > 0 {
		result.Basis = constraints.TextHash(fmt.Sprintf("%s/%#v/%t", result.Basis, selection, result.describe))
	}
	if classes.scopes != (ruleScopes{}) {
		result.Basis = constraints.TextHash(fmt.Sprintf("%s/%#v", result.Basis, classes.scopes))
	}
	for _, fact := range result.facts {
		result.Basis = constraints.TextHash(result.Basis + "\x00" + fact.observed)
		result.approval = constraints.TextHash(result.approval + "\x00" + fact.observed)
	}
	result.current = func(checkCtx context.Context) bool {
		if checkCtx.Err() != nil {
			return false
		}
		// A transient read can resolve while policy or session state changes.
		// Check those bindings after any retry, even at final dispatch.
		if in.AutonomousRules != nil {
			root, rules, err := reads.load(checkCtx, in.AutonomousRules)
			if checkCtx.Err() != nil || root != in.ruleCheckout || lookupCause(err) != result.lookup {
				return false
			}
			if err == nil && ruleSnapshot(rules) != ruleBasis {
				return false
			}
		}
		for _, fact := range result.facts {
			if fact.observe(checkCtx) != fact.observed {
				return false
			}
		}
		if security.policyCurrent != nil && !security.policyCurrent() {
			return false
		}
		if policyResolved && alignmentPolicyMode() != in.AlignmentPolicy {
			// The drift policy decides whether and how the goal was judged.
			return false
		}
		fresh, err := constraints.Load(in.Scope)
		if err != nil || fresh.Recovery != nil || constraints.DriftDeclined(fresh, legacyAction) || constraints.CatalystDeclined(fresh, chatAction) || constraints.DecisionBasis(fresh) != basis || len(judged) > 0 && lms.ResolveActionJudge(in.Scope.Provider) != selection {
			return false
		}
		return in.AutonomousRules != nil || in.CurrentRules == nil || ruleSnapshot(in.CurrentRules()) == ruleBasis
	}
	result.settleProbation()
	result.settleChatRules(ctx, in, state, security, reading)
	result.owe(ctx, late, rules)
	result.finish(in.Activity)
	if err == nil {
		digests := constraints.SessionActionDigests(ctx, in.Scope, state, chatAction, cmp.Or(undescribedAction(in), chatAction))
		result.actionDigest, result.plainAction = digests[0], digests[1]
	}
	result.trace(in)
	return result
}

// recordRevisions keeps the revision of each rule and of the goal this action
// is checked against, for the trace.
func (e *CatalystActionEvaluation) recordRevisions(state constraints.State, rules []constraints.ActiveRule) {
	e.revisions, e.ruleText = map[string]string{}, map[string]string{}
	for _, c := range state.AllConstraints() {
		e.ruleText[constraints.SourceSession+"\x00"+c.UID] = c.Text
		e.revisions[constraints.SourceSession+"\x00"+c.UID] = strconv.Itoa(c.Revision)
	}
	if goal := state.EffectiveGoal(); goal.Text != "" {
		if goal.Status != constraints.GoalReleased {
			e.goal = goal.Text
		}
		e.revisions["goal\x00"+constraints.GoalItemID] = strconv.Itoa(goal.Revision)
	}
	e.checkRevisions, e.probation = map[string]string{}, map[string]bool{}
	for _, r := range rules {
		key := r.Source + "\x00" + r.UID
		e.ruleText[key] = cmp.Or(r.Text, r.Label)
		if r.RevisionUID != "" {
			e.revisions[key] = r.RevisionUID
		}
		if r.CheckRevisionUID != "" {
			e.checkRevisions[key] = r.CheckRevisionUID
		}
		if r.Probation() {
			e.probation[key] = true
		}
	}
}

// probationSuffix ends the recorded reason of a finding a rule in probation
// let through.
const probationSuffix = " The rule is in probation, so the action proceeds."

// settleProbation turns every row of a rule in probation into what it is: a
// record of what the rule, enforced, would have done, which never asks, holds
// or denies and which the agent is not told. A decided violation is a quiet
// advisory finding; an undecided answer (an exact check that could not
// evaluate included) stays undecided, so it is never counted as an
// evaluation. Either is marked wouldStop when the enforced rule would have
// held or denied the action. Scope and class rows only gain the mark, so
// that no row of the rule binds the action (CatalystReview.validate).
func (e *CatalystActionEvaluation) settleProbation() {
	for i := range e.Checks {
		c := &e.Checks[i]
		if !e.probation[c.Group+"\x00"+c.RuleUID] || c.RuleUID == "" {
			continue
		}
		c.probation = true
		if (c.Method == "scope" && !c.unevaluated) || c.Method == "class" {
			continue
		}
		undecided := c.Fallback || c.Skipped || c.unevaluated
		if c.Verdict == catalystDeny {
			c.wouldStop, c.Verdict = true, catalystAllow
			c.Reason = strings.TrimSuffix(c.Reason, " Review is required before execution.") + probationSuffix
			c.privateReason = strings.TrimSuffix(c.privateReason, " Review is required before execution.")
		}
		switch {
		case undecided:
			c.Advisory, c.Fallback = false, true
			if c.unevaluated && c.privateReason == "" {
				c.privateReason = "The exact check could not evaluate the action."
			}
		case c.wouldStop || c.Advisory:
			c.Advisory, c.quiet = true, true
		}
	}
}

// waitForExtraction waits a moment for the latest prompt's goal and rules;
// tests shorten it.
var waitForExtraction = constraints.WaitAppliedFor

// retryExtraction starts the detached extraction child for a retry; tests
// replace it.
var retryExtraction = spawnExtraction

// extractionFallback keeps a session whose latest prompt could not be
// extracted, or is still being read, from being blocked. After a failure, a
// bounded retry of the extraction starts when one is due. Meanwhile the action is checked against the last applied goal
// and session rules (state is changed to that view, for this evaluation only)
// and against the restrictions the unread prompts state, as uncompiled judged
// session rules. Coverage records identify the fallback until extraction lands.
func (e *CatalystActionEvaluation) extractionFallback(logger *log.Logger, scope constraints.Scope, state *constraints.State) []constraints.ActiveRule {
	if rev, ok := constraints.ClaimExtractionRetry(scope); ok {
		retryExtraction(logger, scope, rev)
	}
	prompts, problem := state.PendingExtraction.Prompts, "could not be read"
	if !constraints.ExtractionFailed(*state) {
		problem = "are still being read"
	}
	state.PendingExtraction = nil
	var rules []constraints.ActiveRule
	for _, text := range constraints.UnreadRestrictions(prompts) {
		uid := unreadRulePrefix + constraints.TextHash(text)[:12]
		rules = append(rules, constraints.ActiveRule{UID: uid, Label: uid, Text: text, Source: constraints.SourceSession, Method: constraints.MethodUncompiled})
	}
	reason := "The latest prompt's goal and session rules " + problem + ", so Catalyst checked this action against the last applied goal and rules"
	if len(rules) > 0 {
		reason += " and the restrictions the latest prompt states"
	}
	e.add(constraints.SourceSession, "", "extraction", catalystAllow, reason+". The action proceeds with this warning until the prompt is read.")
	c := &e.Checks[len(e.Checks)-1]
	if devconfig.Standalone() {
		c.Fallback = true
		c.privateReason = "The latest prompt could not be extracted."
	} else {
		c.Advisory = true
	}
	return rules
}

func catalystActiveRules(in PerCallInput, state constraints.State, frame perCallFrame) []constraints.ActiveRule {
	// The rules in probation are evaluated too; settleProbation makes their
	// findings records that stop nothing.
	rules := evaluatedRules(in.Rules, state, frame.kind == constraints.CallCommand && len(frame.call.Changes) > 0, true)
	// The older gate owns exact session checks separately. Add the compiled CEL
	// and contextual advisory checks here for the unified pre-action pass.
	for _, c := range state.AllConstraints() {
		if c.Released || c.Check == nil {
			continue
		}
		r := constraints.ActiveRule{UID: c.UID, RevisionUID: strconv.Itoa(c.Revision), Label: c.ID, Text: c.Text, Source: constraints.SourceSession}
		switch c.Check.Kind {
		case constraints.KindCEL:
			r.Method, r.Expr, r.Kinds, r.Paths = constraints.MethodExact, c.Check.Expr, c.Check.AppliesTo.Kinds, c.Check.AppliesTo.Paths
		case constraints.KindAdvisory:
			r.Method, r.Kinds, r.Scope = constraints.MethodJudged, c.Check.AppliesTo.Kinds, c.Check.AppliesTo.Paths
		default:
			continue
		}
		rules = append(rules, r)
	}
	for _, r := range in.Rules {
		if r.Status != "active" && r.Status != constraints.RuleProbation || slices.ContainsFunc(rules, func(a constraints.ActiveRule) bool { return a.UID == r.RuleUID && a.Source == ruleSource(r.ScopeType) }) {
			continue
		}
		trigger := decodeRuleTrigger(r.Trigger)
		rules = append(rules, constraints.ActiveRule{UID: r.RuleUID, RevisionUID: r.RuleRevisionUID, CheckRevisionUID: RuleCheckRevision(r), Status: r.Status,
			Label: r.Label, Text: r.Instruction, Scope: trigger.Paths, Selector: trigger.Selector, Source: ruleSource(r.ScopeType), Method: constraints.MethodJudged, Action: r.OnViolation})
	}
	return rules
}

// Keep per-call observations with the same invocation as the provider dispatch.
func (e CatalystActionEvaluation) trace(in PerCallInput) {
	capture, err := devconfig.ResolveContentCaptureFor(in.Scope.Provider)
	checks := slices.Clone(e.Checks)
	considered := make([]Considered, 0, len(checks))
	for i := range checks {
		c := &checks[i]
		revision := e.revisions[c.Group+"\x00"+c.RuleUID]
		checkRevision := e.checkRevisions[c.Group+"\x00"+c.RuleUID]
		c.RuleUID = structuralLabel(c.RuleUID)
		if err != nil || !capture || in.Activity.ContentPrivate {
			c.Reason = "The " + c.Method + " check returned " + c.Verdict + "."
			if c.Skipped {
				c.Reason = "The evidence was withheld."
				if c.Verdict == catalystDeny {
					c.Reason += " Review is required before execution."
				}
			}
			if c.Fallback {
				switch {
				case c.privateReason != "":
					c.Reason = c.privateReason
				case c.Method == "jev":
					c.Reason = "Jev could not decide. This check defaults to ALLOW."
				default:
					c.Reason = "The check had incomplete evidence and allowed the action."
				}
			}
		} else {
			c.Reason = TruncateBytes(redact(c.Reason), 450)
		}
		result := "ok"
		if c.Advisory && c.Verdict != catalystDeny {
			// The action proceeds with a warning, whether or not the check
			// was decided: a warning is never counted as a pass or a hold.
			result = "advisory"
		} else if c.Skipped {
			result = "skipped"
		} else if c.Fallback {
			result = "unsure"
		} else if c.Verdict == catalystDeny {
			result = "breaks"
		}
		kind := "pass"
		if _, gap := c.gapNotice(); gap {
			kind = "gap"
		} else if result == "advisory" {
			kind = "finding"
		}
		var judged *lms.JudgeObservation
		if c.Method == "jev" {
			judged = &c.observation
		}
		considered = append(considered, Considered{JudgeObservation: judged, Kind: kind, RuleUID: c.RuleUID, Source: c.Group, Method: c.Method, Result: result, Reason: c.Reason,
			RevisionUID: structuralLabel(revision), Quiet: c.quiet, Probation: c.probation, WouldStop: c.wouldStop, CheckRevisionUID: structuralLabel(checkRevision)})
	}
	// Content-free counts: judged items that applied, items the judge
	// decided, scorer questions asked and the judge stage's duration.
	judging := catalystJudging{}
	if e.judging != nil {
		judging = *e.judging
	}
	detail := map[string]any{"tool": structuralLabel(in.Tool), "verdict": e.Verdict, "checks": checks, "considered": considered, "judge": judging}
	if e.pathScopes != nil {
		detail["path_scopes"] = map[string]int{"compared": e.pathScopes[0], "outside": e.pathScopes[1]}
	}
	if e.actionDigest != "" {
		// Keyed by the session's secret salt: it tells repeats of one action
		// in this session apart from other actions and says nothing of its
		// content (constraints.SessionActionDigest).
		detail["action_digest"] = e.actionDigest
	}
	r := in.Activity.Record(trace.Record{Provider: in.Scope.Provider, SessionID: in.Scope.SessionID, Stage: trace.StagePerCall, Outcome: "catalyst", Detail: detail})
	if r.Activity != nil {
		r.Activity.Hold = &trace.HoldEvidence{Action: e.plainAction, Acts: e.Verdict != catalystDeny && acts(in)}
	}
	trace.Emit(r)
}

func ruleReason(rule constraints.ActiveRule, reason string) string {
	label := structuralLabel(rule.Label)
	if label == "" {
		label = structuralLabel(rule.UID)
	}
	if rule.Source == "goal" {
		label = "Goal alignment"
	}
	if label == "" {
		return reason
	}
	return label + ": " + reason
}

func catalystJudgeItem(rule constraints.ActiveRule, kind, evidence string) adjudicationItem {
	scope := rule.Source
	if scope == "goal" {
		scope = constraints.SourceSession
	}
	if scope == constraints.SourcePersonal {
		scope = "user"
	}
	action := decide.ActionBlock
	switch rule.Source {
	case "goal":
		// The drift policy's action: warn, or block (goalCheckAction).
		if rule.Action == decide.ActionWarn {
			action = decide.ActionWarn
		}
	case constraints.SourceSession:
		action = decide.ActionAcknowledge
	default:
		action = judgedAction(rule.Action)
	}
	return adjudicationItem{rule: rule, input: lms.AdjudicationItem{Criterion: TruncateBytes(redact(rule.Text), 1400), Kind: kind, Scope: scope, Action: action, Evidence: TruncateBytes(redact(evidence), 600)}}
}

// judgedAction is a judged repository or personal rule's action in force. A
// judged check cannot tell before a call runs what it covers, so a rule that
// says block or approve asks instead (rulefile.FileRule.JudgedAsks), as does
// a rule with no action or an unknown one (the rule-file default).
func judgedAction(action string) string {
	switch action {
	case decide.ActionWarn, decide.ActionAllow:
		return action
	}
	return decide.ActionAcknowledge
}

// asksOnViolation reports a repository or personal rule that holds a
// violation for review.
func asksOnViolation(rule constraints.ActiveRule) bool {
	return (rule.Source == constraints.SourceRepo || rule.Source == constraints.SourcePersonal) && judgedAction(rule.Action) == decide.ActionAcknowledge
}

// judgedHolds is the outcome table of a judged item: whether its result holds
// the action for review. A result that does not hold and is not compliant lets
// the action proceed with a visible warning; nothing judged is ever allowed
// silently, and no hold here is ever NonOverridable.
//
//   - A warn or allow rule never holds.
//   - An acknowledge rule (including a judged block or approve, which asks)
//     holds a violation. An undecided answer holds only when its author wrote
//     block or approve: a rule that asks is checked against every action, and
//     would otherwise hold reads and edits it says nothing about. A check that
//     did not run follows its on_timeout: allow warns, anything else holds.
//   - A session rule has no setting: only a decisive violation holds.
//   - The goal holds a decisive conflict under a block action and otherwise
//     warns.
func (e *CatalystActionEvaluation) judgedHolds(rule constraints.ActiveRule, result judgedResult) bool {
	if result == judgedCompliant {
		return false
	}
	switch rule.Source {
	case "goal":
		return result == judgedViolating && rule.Action != decide.ActionWarn
	case constraints.SourceSession:
		return result == judgedViolating
	}
	if judgedAction(rule.Action) != decide.ActionAcknowledge {
		return false
	}
	if result == judgedInsufficient {
		return rule.Action == decide.ActionBlock || rule.Action == decide.ActionApprove
	}
	return result != judgedNotChecked || e.timeouts[rule.Source+"\x00"+rule.UID] != decide.ActionAllow
}

// catalystRuleWarning names the rule and the action it runs under, so the agent
// sees which rule raised the warning and that it did not stop the action.
func catalystRuleWarning(rule constraints.ActiveRule, reason string) string {
	if rule.Source == "goal" {
		return ruleReason(rule, reason)
	}
	label := structuralLabel(rule.Label)
	if label == "" {
		label = structuralLabel(rule.UID)
	}
	action := decide.ActionWarn
	if rule.Source != constraints.SourceSession {
		action = judgedAction(rule.Action)
	}
	prefix := "Rule"
	if label != "" {
		prefix += " " + label
	}
	return prefix + " (" + action + "): " + reason
}

// judgedFinding records a judged rule's result under the outcome table. A
// result the table does not hold proceeds as a visible warning; a held one
// asks for review. An undecided result that holds says that review is required.
func (e *CatalystActionEvaluation) judgedFinding(rule constraints.ActiveRule, method string, result judgedResult, reason, path string) *CatalystActionCheck {
	verdict, advisory := catalystAllow, false
	switch {
	case result == judgedCompliant:
		reason = ruleReason(rule, reason)
	case !e.judgedHolds(rule, result):
		advisory = true
		reason = catalystRuleWarning(rule, e.denialDetail(reason+" The action proceeds with this warning.", rule.Text, path))
	default:
		verdict = catalystDeny
		if result != judgedViolating {
			reason += " Review is required before execution."
		}
		reason = ruleReason(rule, e.denialDetail(reason, rule.Text, path))
	}
	e.add(rule.Source, rule.UID, method, verdict, reason)
	check := &e.Checks[len(e.Checks)-1]
	check.Advisory = advisory
	return check
}

// judgedWithheld records a judged rule whose evidence was withheld. The
// evidence is never sent anywhere; the rule treats the check as not run.
func (e *CatalystActionEvaluation) judgedWithheld(rule constraints.ActiveRule, method, reason string) {
	check := e.judgedFinding(rule, method, judgedNotChecked, reason, "")
	check.Skipped = true
	if check.Verdict == catalystDeny {
		// The withheld rule is not named when its evidence is private.
		check.Reason = reason + " Review is required before execution."
	}
}

// A broad contextual rule can govern a read. Give the judge the observed
// effect alongside the action and its target, without deciding the rule for it.
func catalystInspectionEvidence(f perCallFrame, in PerCallInput) string {
	if f.changing || f.external != nil || len(f.call.Changes) > 0 {
		return ""
	}
	if f.kind == constraints.CallCommand {
		// perCallChangeForEffect only clears changing for a known read-only shell effect.
		if target := constraints.ShellReadTarget(in.Tool, in.Input, in.Cwd); target != "" {
			return inspectionTargetEvidence(target)
		}
		return "OpenBox classified this command as read-only. It proposes no file changes."
	}
	// The default kind for an unfamiliar tool is read. Only name confirmed native reads.
	switch f.call.Input.Action.Tool {
	case "Read", "read_file", "NotebookRead":
		return inspectionTargetEvidence(f.call.Input.Action.Target)
	case "Glob", "Grep", "LS", "search", "glob", "grep":
		return "This tool only reads or searches existing files. It proposes no file changes."
	}
	return ""
}

func provablyReads(f perCallFrame, inspection string) bool {
	return !f.changing && inspection != ""
}

func inspectionTargetEvidence(target string) string {
	if target == "" || len(target) > 350 || strings.ContainsAny(target, "\r\n") {
		return "The proposed action is a file inspection."
	}
	return lms.InspectionPrefix + target + "."
}

// proposedEffect describes each native edit by its destination and its before
// and after text. An MCP call that changes no local file adds its input, without
// credentials. Shell commands and other tools retain their native evidence.
func proposedEffect(f perCallFrame) string {
	if len(f.connector) != 0 && f.kind != constraints.CallCommand && len(f.call.Input.Action.Changes) == 0 {
		if input := connectorInput(f.connector); input != "" {
			return f.action() + "\nInput: " + input
		}
	}
	if f.external != nil || f.kind != constraints.CallChange || len(f.call.Input.Action.Changes) == 0 {
		return f.action()
	}
	var b strings.Builder
	for _, change := range f.call.Input.Action.Changes {
		fmt.Fprintf(&b, "Proposed file change: %s %q (coverage: %s).\n", change.Op, change.Path, change.Coverage)
		if change.OldPath != "" {
			fmt.Fprintf(&b, "Previous path: %q.\n", change.OldPath)
		}
		for _, part := range []struct {
			label string
			lines []string
		}{
			{"Text removed", change.Removed}, {"Text added", change.Added},
		} {
			if len(part.lines) != 0 {
				b.WriteString(part.label + ":\n")
			}
			for _, line := range part.lines {
				b.WriteString(line + "\n")
				if b.Len() >= 6000 {
					return b.String()
				}
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// The judge pass of the rules in probation, which runs after every other
// judged item: it starts only with probationJudgeFloor of the judge's time
// left, and takes at most probationJudgeCap of it, so a rule that stops
// nothing never costs an enforced rule its answer, nor holds the call long.
const (
	probationJudgeFloor = 5 * time.Second
	probationJudgeCap   = 8 * time.Second
	// probationNotJudged is the fixed reason of a rule in probation the judge
	// had no time left for.
	probationNotJudged = "The checker's time went to the enforced rules, so this rule in probation was not checked."
)

// judgeItems judges items, the goal's and the enforced rules', and then, in a
// pass of their own, the rules in probation. A failed request voids every
// item it carried, so the two never share one.
func (e *CatalystActionEvaluation) judgeItems(ctx context.Context, logger *log.Logger, in PerCallInput, f perCallFrame, attempt constraints.Attempt, items, probation []adjudicationItem, selection lms.ActionJudgeSelection, security RuntimeATRDecision) {
	if len(items)+len(probation) == 0 {
		return
	}
	// Both passes order their questions by the same effect, read once.
	var known *alwaysAskItem
	var read sync.Once
	effect := func(ctx context.Context) *alwaysAskItem {
		read.Do(func() { known = criticalEffect(ctx, in, *e, security) })
		return known
	}
	start := time.Now()
	stage := &catalystJudging{Items: len(items) + len(probation)}
	defer func() {
		stage.DurationMS = time.Since(start).Milliseconds()
		e.judging = stage
	}()
	if in.Activity.ContentPrivate {
		// Private evidence stays withheld: nothing reaches the judge, and each
		// rule treats the check as one that did not run.
		for _, item := range append(slices.Clone(items), probation...) {
			e.judgedWithheld(item.rule, "jev", withheldCheckReason)
		}
		return
	}
	deadline := time.Now().Add(autonomousBudget)
	if d, ok := ctx.Deadline(); ok && d.Add(-autonomousReserve).Before(deadline) {
		deadline = d.Add(-autonomousReserve)
	}
	var judge lms.ActionJudge
	judgeFor := func(ctx context.Context) (lms.ActionJudge, string) {
		switch {
		case ctx.Err() == context.DeadlineExceeded:
			return nil, "The checker timed out before scoring this check."
		case ctx.Err() == context.Canceled:
			return nil, "This check was canceled before scoring."
		}
		if judge == nil {
			judge = lms.NewActionJudge(selection, logger)
		}
		if judge == nil {
			return nil, "The configured checker is unavailable."
		}
		return judge, ""
	}
	if len(items) > 0 {
		e.judgePass(ctx, f, attempt, items, deadline, stage, judgeFor, effect)
	}
	if len(probation) == 0 {
		return
	}
	if time.Until(deadline) < probationJudgeFloor {
		for _, item := range probation {
			e.add(item.rule.Source, item.rule.UID, "jev", catalystAllow, ruleReason(item.rule, probationNotJudged))
			check := &e.Checks[len(e.Checks)-1]
			check.Skipped, check.Fallback, check.privateReason = true, true, probationNotJudged
		}
		return
	}
	if capped := time.Now().Add(probationJudgeCap); capped.Before(deadline) {
		deadline = capped
	}
	e.judgePass(ctx, f, attempt, probation, deadline, stage, judgeFor, effect)
}

// judgePass judges items before deadline and records each one's finding. The
// judge is asked in the order of questionOrder, and the findings keep the
// order of items. effect names the action's critical effect, if it has one.
func (e *CatalystActionEvaluation) judgePass(ctx context.Context, f perCallFrame, attempt constraints.Attempt, items []adjudicationItem, deadline time.Time,
	stage *catalystJudging, judgeFor func(context.Context) (lms.ActionJudge, string), effect func(context.Context) *alwaysAskItem) {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	judge, notChecked := judgeFor(ctx)
	outcomes := make([]adjudicationOutcome, len(items))
	if judge != nil {
		action, order := proposedEffect(f), []int{0}
		if len(items) > 1 {
			order = questionOrder(action, effect(ctx), items)
		}
		asked := make([]adjudicationItem, len(items))
		for place, i := range order {
			asked[place] = items[i]
		}
		// Each item is scored as its own question. A failed or unscored item
		// never erases another item's valid verdict.
		answers, exchanges := runAdjudication(ctx, f.s, judge, attempt, action, asked)
		stage.Exchanges += exchanges
		for place, i := range order {
			outcomes[i] = answers[place]
			switch answers[place].fallback {
			case adjudicationUnscored, adjudicationTimedOut, adjudicationTooLarge:
			default:
				stage.AskedInTime++
			}
			if result, _ := catalystJudgedResult(answers[place]); result == judgedViolating {
				stage.ViolatedAt = append(stage.ViolatedAt, stage.placed+place+1)
			}
		}
	}
	stage.placed += len(items)
	for i, item := range items {
		result, reason := judgedNotChecked, notChecked
		if judge != nil {
			result, reason = catalystJudgedResult(outcomes[i])
		}
		if result != judgedNotChecked {
			stage.Scored++
		}
		check := e.judgedFinding(item.rule, "jev", result, reason, actionFile(f))
		check.scored = result != judgedNotChecked
		if check.scored {
			check.observation = outcomes[i].score.Observation()
		}
		check.observation.Cut = outcomes[i].cut
		if undecided := result == judgedInsufficient || result == judgedNotChecked; undecided {
			// The fixed diagnosis carries no content, so the trace can show it
			// when capture is off.
			check.Fallback, check.privateReason = true, reason
			if check.Verdict == catalystDeny {
				check.privateReason += " Review is required before execution."
			}
		}
		// The judge read the action and found too little in it to decide a
		// rule that only warns: the agent has nothing to act on, so the
		// finding stays in the trace and the Timeline. A check that did not
		// run still warns, and so does a rule that asks, whose hold this was.
		if result == judgedInsufficient && check.Advisory && !asksOnViolation(item.rule) {
			check.quiet = true
		}
	}
}

// catalystJudgedResult reads one judged item's outcome as the table's result
// and the content-free reason that explains it.
func catalystJudgedResult(o adjudicationOutcome) (judgedResult, string) {
	switch o.fallback {
	case "":
	case adjudicationUnscored:
		return judgedNotChecked, "The checker's time ran out before it scored this check."
	case adjudicationTooLarge:
		return judgedNotChecked, "The evidence for this check is too large to score, so it was not checked."
	default:
		return judgedNotChecked, "Jev evaluation failed (" + o.fallback + ")."
	}
	switch {
	case o.verdict.Result == "compliant":
		return judgedCompliant, cmp.Or(o.verdict.Reason, "Jev returned ALLOW for this check.")
	case o.verdict.Verdict == catalystDeny:
		return judgedViolating, cmp.Or(o.verdict.Reason, "Jev returned DENY for this check.")
	}
	return judgedInsufficient, "Jev could not decide this check."
}

// Keep previously compiled absolute path and token checks effective with their
// original checkout and exception semantics. New exact session rules use CEL.
func (e *CatalystActionEvaluation) legacySessionRules(state constraints.State, effect constraints.MCPEffect, attempt constraints.Attempt) {
	// Protection is evaluated separately so a protected path does not short-circuit
	// evaluation of the session constraints in the same action.
	state.Protection = nil
	typed := effect.Decide(state, attempt)
	for _, c := range state.AllConstraints() {
		if c.Released || c.Check == nil || (c.Check.Kind != constraints.KindPathScope && c.Check.Kind != constraints.KindDesignTokens) {
			continue
		}
		verdict := catalystAllow
		var reasons []string
		incomplete, unchecked := false, false
		for _, finding := range typed.Passed {
			if finding.ConstraintUID != c.UID {
				continue
			}
			reason := ""
			switch finding.Result {
			case constraints.ResultSuppressed:
				reason = "The developer previously marked this match as incorrect."
			case constraints.ResultViolation:
				reason = "The developer made a session exception for this rule."
			case constraints.ResultUnavailable:
				incomplete = true
				reason = "The legacy session check could not verify this action and allowed it under its unavailable-evidence policy."
				if strings.HasPrefix(finding.Reason, constraints.OverriddenPrefix) {
					reason = "The legacy session check could not verify this action. The developer granted an exception for this exact call."
				}
			}
			if reason != "" && !slices.Contains(reasons, reason) {
				reasons = append(reasons, reason)
			}
		}
		for _, finding := range typed.Findings {
			if finding.ConstraintUID == c.UID {
				verdict, unchecked = catalystDeny, finding.Result == constraints.ResultUnavailable
				reasons = append(reasons, e.denialDetail("The attempted action violates the session rule.", c.Text, finding.Path))
				break
			}
		}
		if len(reasons) == 0 {
			reasons = append(reasons, "The legacy session check did not find a violation.")
		}
		e.add(constraints.SourceSession, c.UID, c.Check.Kind, verdict, ruleReason(constraints.ActiveRule{Label: c.ID}, strings.Join(reasons, " ")))
		e.Checks[len(e.Checks)-1].Fallback = incomplete && verdict == catalystAllow
		e.Checks[len(e.Checks)-1].unevaluated = unchecked
	}
}
