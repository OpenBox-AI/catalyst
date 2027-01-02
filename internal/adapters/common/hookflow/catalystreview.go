package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type CatalystReview struct {
	bindsInput bool
	receipt    *atrReceipt
	reason     string
	validate   func(context.Context, json.RawMessage) bool
	matches    func(EnforceTarget) bool
	authorized func()
	// remember keeps the action for the action history and, when a rule of
	// this session or of the organization reads it, for the session history.
	remember func(organizationReads bool)
	scope    constraints.Scope
}

func reviewPreference() (bool, error) {
	home, err := devconfig.Home()
	if err != nil {
		return false, err
	}
	on, _, _, err := settings.ResolveAutonomousJudging(store.Dir(home))
	return on, err
}

// ReviewCatalystAttempt emits a refusal immediately, or returns the local
// authorization for the final gate to recheck before native dispatch.
func ReviewCatalystAttempt(ctx context.Context, stdout io.Writer, logger *log.Logger, in PerCallInput, security *RuntimeATRDecision) *CatalystReview {
	private := in.Activity.ContentPrivate
	in.Activity = TraceActivityFrom(ctx).ForEvaluation(in.Scope)
	in.Activity.ContentPrivate = in.Activity.ContentPrivate || private
	if security == nil {
		security = &RuntimeATRDecision{}
	}
	var given guidance
	deny := func(reason string) *CatalystReview {
		if given.lead != "" && strings.Contains(reason, given.lead) {
			in.Activity = in.Activity.withCorrection(given)
		}
		outcome := "unavailable"
		defer func() { security.receipt.afterWrite(stdout, outcome) }()
		writeAutonomousDeny(stdout, logger, in.Contract, in.Scope, in.Activity, "DENY — "+reason)
		outcome = "blocked"
		return nil
	}
	identity, _ := ctx.Value(toolIdentity{}).(toolIdentity)
	p := &PersonalWarn{scope: in.Scope, cwd: in.Cwd, agent: identity.agent, permissionMode: in.PermissionMode, catalyst: true}
	// A recognized response is always consumed by a native refusal. It can
	// record a choice only while agent review is enabled and security allows it.
	if observedShell(in.Tool) {
		command, ok := shellcmd.FromToolInput(in.Input)
		if ok && catalystEmbeddedResponse(command) {
			in.Activity = in.Activity.withHold(trace.HoldEvidence{Reply: true})
			return deny(catalystResponseAlone)
		}
		if ok && catalystResponsePrefix.MatchString(command) {
			enabled, err := reviewPreference()
			if security.Final != "ALLOW" || security.NonOverridable || err != nil || !enabled {
				clearPersonalWarn(ctx, p, in.Activity)
				in.Activity = in.Activity.withHold(trace.HoldEvidence{Reply: true})
				return deny("An agent decision cannot be accepted in the current review mode.")
			}
			if p.RouteResponse(ctx, logger, stdout, in.Contract, in.Activity, in.Tool, in.Input, in.RedactReason, in.Activity.ContentPrivate) {
				security.receipt.afterWrite(stdout, "blocked")
				return nil
			}
		}
	}
	in.claimReminders = true
	ev := EvaluateCatalystAction(ctx, logger, in, *security)
	if len(ev.ReminderHold) > 0 {
		writeReminderHold(stdout, logger, in, ev.ReminderHold, ev.reminderTurn)
		security.receipt.afterWrite(stdout, "held_for_reminder")
		return nil
	}
	if ev.Verdict == catalystDeny {
		in.Activity = in.Activity.withHold(holdEvidence(in, ev, *security, identity.agent))
	}
	reason := ev.Reason
	approved := false
	approvalSetting := false
	var inspection string
	var route holdRoute
	var chatReceipt *constraints.CatalystReceipt
	var consumeTransfer func(context.Context) bool
	if ev.transfer != nil || in.transferRequest != nil {
		if identity.agent != "" || ev.transfer == nil || ev.NonOverridable || ev.Verdict != catalystDeny || security.Final != catalystAllow || !ev.current(ctx) {
			return deny("The transfer cannot be verified or another check denied it. Stop and review the request.")
		}
		for _, c := range ev.Checks {
			if c.Verdict == catalystDeny && c.Method != "transfer" {
				return deny(reason)
			}
		}
		var notice string
		consumeTransfer, approvalSetting, notice = reviewTransfer(ctx, in, ev, *security)
		if consumeTransfer == nil {
			if r := in.transferRequest; r != nil && in.ToolUseID == r.original && r.asked.Load() {
				in.Activity = in.Activity.withAsked(trace.AskedDeveloper, 0)
			}
			return deny(reason + " " + notice)
		}
		approved = true
		reason = "The developer confirmed this transfer once."
	}
	switch {
	case consumeTransfer != nil:
	case ev.Verdict == "ALLOW":
		if err := p.invalidateInterveningAction(ctx, in.Activity); err != nil {
			return deny(personalWarnClearError)
		}
	case ev.waits || ev.corrects:
		// Nobody is asked: the agent waits a moment, or follows a chat
		// rule's correction.
		if err := p.invalidateInterveningAction(ctx, in.Activity); err != nil {
			return deny(personalWarnClearError)
		}
		if ev.waits {
			return deny(reason + " Wait a few seconds and retry the same action. Continue other safe work meanwhile. Do not ask the developer about it." + in.Activity.traceHold(ev))
		}
		in.Activity = in.Activity.withHoldRoute(holdRoute{row: "correction", owner: settledByRevision})
		given = ev.correctChatRules(ctx, in, identity.agent, *security)
		return deny("Catalyst held this action.\n" + given.lead + given.reason(reason) + chatRuleRepeat + catalystRevise + in.Activity.traceHold(ev))
	case ev.Verdict == "DENY" && ev.gitOnly():
		if err := p.invalidateInterveningAction(ctx, in.Activity); err != nil {
			return deny(personalWarnClearError)
		}
		return deny(reason + " Every action in this project stays blocked until then, so stop and tell the developer once. Do not change the rules or their permissions." + in.Activity.traceHold(ev))
	case ev.Verdict == "DENY":
		enabled, err := reviewPreference()
		// The correction belongs to a refusal, so only a refusal counts it.
		guide := sync.OnceValue(func() guidance {
			given = ev.guide(ctx, in, identity.agent, *security)
			return given
		})
		// With autonomous judging OFF, the developer can release a hard
		// block once, except organization policy, an unreadable session
		// state and an action already declined: asked in the chat, answered
		// by the explicit form only, and recorded only once the developer
		// confirms it in the out-of-band system prompt. A bundled ATR denial
		// from a partial scan is released as a hard block is. Where this
		// machine has no such prompt, a hard block is not releasable.
		bypass, protection, releasable := catalystChatRoute(ev, *security)
		// A secret that left this computer cannot be taken back, so only the
		// developer releases a hold on sending one, and only in the system
		// prompt, whatever "Let my agent decide" says.
		secret := err == nil && releasable && !ev.NonOverridable && sendsSecret(ctx, in, *security)
		if secret && bypass == "" {
			bypass, protection = secretStop, secretStopLabel
		}
		unconfirmable := err == nil && (!enabled || secret) && bypass != "" && !CatalystConfirmAvailable()
		if err == nil {
			route = routeHold(ctx, in, ev, *security, identity.agent, enabled, false)
			in.Activity = in.Activity.withHoldRoute(route)
			if route.owner == settledByRevision {
				if g := guide(); g.lead != "" {
					if err := p.invalidateInterveningAction(ctx, in.Activity); err != nil {
						return deny(personalWarnClearError)
					}
					return deny("Catalyst held this action.\n" + g.lead + g.reason(reason) + catalystRevise + in.Activity.traceHold(ev))
				}
				// The correction could not be counted or was just given to a
				// parallel call, so the next row that matches decides.
				route = routeHold(ctx, in, ev, *security, identity.agent, enabled, true)
				in.Activity = in.Activity.withHoldRoute(route)
			}
			ev.question, ev.questionReason = route.question(in, ev, *security)
			ev.same = route.sameAction(in)
		}
		if ev.NonOverridable && (err != nil || enabled || !releasable) || unconfirmable {
			if err := p.invalidateInterveningAction(ctx, in.Activity); err != nil {
				return deny(personalWarnClearError)
			}
			if unconfirmable && (!ev.NonOverridable || releasable) {
				reason += " Releasing it would bypass " + bypass + ", which needs the developer's confirmation in a system prompt outside the chat, and this machine has no such prompt OpenBox can use, so it cannot be released from the chat."
			}
			g := guide()
			if route.owner != "" {
				in.Activity.traceHold(ev)
			}
			return deny(g.lead + reason + hardBlockAlternative(ev.Checks, *security, g))
		}
		if err != nil {
			g := guide()
			return deny(g.lead + reason + " The review setting could not be read." + g.or(" Revise the proposed action or stop."))
		}
		// Such a session keeps the agent's decisions but no question for the
		// developer (constraints.storedState).
		noQuestions := in.Scope.RuleDecisionsOnly
		if route.owner == settledByDeveloper && identity.agent != "" && !noQuestions {
			if err := p.invalidateInterveningAction(ctx, in.Activity); err != nil {
				return deny(personalWarnClearError)
			}
			in.Activity = in.Activity.withAsked(trace.AskedMainAgent, 0)
			g := guide()
			return deny(g.lead + g.reason(reason) + subagentReport + in.Activity.traceHold(ev))
		}
		approvalSetting = enabled
		if enabled && !secret {
			clearOtherModeQuestions(ctx, in.Scope, true)
			// With autonomous judging ON, the acting agent reviews every
			// finding it can be bound to, and revises the action for any
			// other. The main agent's hold is also asked in the chat: an
			// agent that may not approve its own guard asks the developer,
			// which ends its turn, and the developer's explicit "Action N:
			// Allow once" on a later prompt releases the exact retry once.
			if security.Final == catalystDeny && ev.describe && security.holdsRule(security.DecidingRule) {
				inspection = atrInspectionBasis(ctx, in)
			}
			bound := p.reviewFindings(in.Activity, ev, *security, inspection) && unambiguousToolInput(in.Input)
			// A decision binds one native call: context reports no thread
			// when the call lacks a thread or a tool call id, since the retry
			// could not then be told from the held attempt.
			thread, _ := p.context(in.Activity)
			if in.Activity.InvocationID == "" {
				thread = "" // the findings have no reference to answer
			}
			if !bound || thread == "" && !noQuestions || !ev.current(ctx) {
				if err := p.invalidateInterveningAction(ctx, in.Activity); err != nil {
					return deny(personalWarnClearError)
				}
				g := guide()
				note := g.lead + in.Activity.catalystDenialRefs(reason, ev.Checks)
				switch {
				case thread == "" && !noQuestions:
					return deny(note + " OpenBox cannot record a decision for this call because the coding agent did not identify the session thread or the tool call. This action cannot be approved." + g.or(" Revise the proposed action or stop."))
				case !bound && security.Final == catalystDeny && security.Coverage != "" && security.Coverage != "complete":
					return deny(note + " The security scan could not cover the whole action, so this finding cannot be approved." + g.or(" Split the command into smaller actions that can each be scanned, or stop."))
				case !bound && security.Final == catalystDeny:
					return deny(note + " This security finding requires a revised action." + g.or(" Revise the proposed action or stop."))
				}
				return deny(note + g.or(" Revise the proposed action to address this finding.") + " Catalyst will check the revised attempt.")
			}
			if route.owner != "" && route.owner != settledByAgent && route.owner != settledByDeveloper {
				in.Activity.traceHold(ev)
				return deny(reason + " This action cannot be released here: its state could not be read, a fixed rule holds it, or the developer declined it. Do not retry it." + guide().or(" Revise the proposed action or stop."))
			}
			if noQuestions {
				// The agent can answer a hold that is its own to settle, but
				// only when the adapter identifies the call.
				if thread == "" || route.owner == settledByDeveloper {
					if err := p.invalidateInterveningAction(ctx, in.Activity); err != nil {
						return deny(personalWarnClearError)
					}
					return deny(in.unanswerable(reason) + in.Activity.traceHold(ev))
				}
				p.elsewhere = in.AnswerElsewhere
			}
			p.route = route
			if route.owner == settledByDeveloper {
				p.developerWhy, p.question = route.why(ev, *security), ev.question
			}
			if identity.agent == "" && bypass == "" && releasable && !noQuestions {
				action, findings := catalystChatAction(in.Tool, in.Cwd, in.Input), catalystFindingsKey(ev, *security, inspection)
				if receipt, ok := p.takeDeveloperRelease(ctx, in.Activity, in.Tool, in.Input, action, ev.approval, findings); ok {
					chatReceipt = &receipt
					reason = developerAllowedLine()
					approved = true
					break
				}
				if catalystReleaseWaits(in.Scope, action, ev.approval, findings, "") {
					return deny(reason + catalystUnreadAnswer + in.Activity.traceHold(ev))
				}
				p.ask = func(s *constraints.State, hold constraints.PersonalWarnDecision) string {
					q := constraints.CatalystQuestion{Action: action, Basis: ev.approval, Findings: findings, Tool: structuralLabel(in.Tool),
						Summary: catalystChatSummary(in, ev), Reason: ev.questionReason, Held: catalystHeldChecks(ev), Refs: hold.Findings, Thread: thread, Origin: hold.Origin, Autonomous: true, Same: ev.same,
						AgentMay: route.owner == settledByAgent, Act: catalystActText(in, ev)}
					asked, ok := constraints.AskCatalyst(s, q, time.Now())
					if !ok {
						p.questionsFull = !constraints.CatalystDeclined(*s, action)
						return ""
					}
					return asked.Label()
				}
				p.closeAsked = func(s *constraints.State) { constraints.CloseCatalystQuestions(s, action, time.Now()) }
				p.origin = func(s constraints.State) string {
					open, _ := constraints.OpenCatalystQuestionFor(s, action, ev.approval, findings, true)
					return open.Origin
				}
			}
			p.notes, p.guide = reason, guide
			reviewActivity := in.Activity
			reviewActivity.ContentPrivate = !ev.describe
			res, held := p.apply(ctx, logger, stdout, in.Contract, reviewActivity, in.Tool, in.Input)
			if held {
				applied := in.Activity.withCorrection(given)
				if p.asked != "" {
					// Unless only the developer may answer, the agent may
					// settle the hold and never show the question.
					to := trace.AskedAgent
					number, _ := strconv.ParseUint(strings.TrimPrefix(p.asked, "Action "), 10, 64)
					if route.owner == settledByDeveloper {
						to = trace.AskedDeveloper
					}
					applied = applied.withAsked(to, number)
				}
				applied.AppliedGovernance("deny", "catalyst", res, reason)
				security.receipt.afterWrite(stdout, "blocked")
				return nil
			}
			if p.admitted == nil || len(p.admitted.Findings) == 0 {
				return deny("The exact retry was not authorized.")
			}
			reason = "The acting agent reviewed the workflow finding and approved this attempt once."
			switch {
			case slices.ContainsFunc(p.findings, func(f personalWarnFinding) bool { return f.category == "privacy" }):
				reason = "The acting agent reviewed the privacy finding and approved this transfer once."
			case security.Final == catalystDeny || slices.ContainsFunc(p.findings, func(f personalWarnFinding) bool { return f.category == "security" }):
				reason = "The acting agent reviewed the local security finding and approved this attempt once."
			}
			approved = true
			break
		}
		// Autonomous judging OFF: the developer answers in the coding-agent
		// chat. An Allow once already recorded for exactly this attempt
		// releases it; otherwise the hold becomes a numbered question. A hold
		// on sending a secret is answered here in both modes.
		if !enabled {
			clearPersonalWarn(ctx, p, in.Activity)
		} else if err := p.invalidateInterveningAction(ctx, in.Activity); err != nil {
			return deny(personalWarnClearError)
		}
		clearOtherModeQuestions(ctx, in.Scope, enabled)
		if !unambiguousToolInput(in.Input) {
			g := guide()
			return deny(g.lead + reason + " The action's input repeats a key, so what the developer approves could differ from what runs." + g.or(" Revise the proposed action or stop."))
		}
		if noQuestions {
			return deny(in.unanswerable(reason) + in.Activity.traceHold(ev))
		}
		if security.Final == catalystDeny && ev.describe && security.holdsRule(security.DecidingRule) {
			inspection = atrInspectionBasis(ctx, in)
		}
		action, findings := catalystChatAction(in.Tool, in.Cwd, in.Input), catalystFindingsKey(ev, *security, inspection)
		// The developer answers the main session's question, so only the
		// main agent's retry spends the answer: a sub-agent's identical call
		// is held, and never uses up the Allow once the main agent retries
		// with.
		if identity.agent != "" {
			if state, err := constraints.Load(in.Scope); err == nil && constraints.HasCatalystRelease(state, action, ev.approval, findings, bypass, time.Now()) {
				return deny(guide().lead + reason + " The developer allowed this exact action once for the main agent; a sub-agent's call cannot use that answer. Report back so the main agent runs it, or stop.")
			}
		}
		if identity.agent == "" && ev.current(ctx) {
			if receipt, ok := takeCatalystChatRelease(ctx, in.Scope, action, ev.approval, findings, bypass, nil); ok {
				chatReceipt = &receipt
				reason = developerAllowedLine()
				if receipt.Bypass != "" {
					reason = "The developer allowed this attempt once in the coding-agent chat, bypassing " + receipt.Bypass + "."
				}
				approved = true
				break
			}
		}
		if identity.agent == "" && catalystReleaseWaits(in.Scope, action, ev.approval, findings, bypass) {
			return deny(reason + catalystUnreadAnswer + in.Activity.traceHold(ev))
		}
		written, refusal := askCatalystInChat(ctx, logger, stdout, in, ev, *security, bypass, protection, action, findings, reason, identity.agent != "", enabled, guide())
		if !written {
			return deny(guide().lead + refusal)
		}
		security.receipt.afterWrite(stdout, "blocked")
		return nil
	default:
		return deny("The local checks did not produce a valid verdict.")
	}
	result := &CatalystReview{reason: reason, receipt: security.receipt, scope: in.Scope}
	result.remember = func(organizationReads bool) { ev.rememberSteps(ctx, logger, in, organizationReads) }
	action := constraints.TextHash(in.Tool + "\x00" + string(in.Input))
	result.matches = func(t EnforceTarget) bool {
		return constraints.TextHash(t.ToolName()+"\x00"+string(t.ToolInput())) == action
	}
	if p.admitted != nil {
		categories := map[string]string{}
		for _, f := range p.findings {
			categories[f.ref] = f.category
		}
		result.authorized = func() {
			// The category tells the timeline what the agent released, for
			// example a privacy transfer.
			for _, ref := range p.admitted.Findings {
				detail := map[string]any{"finding_ref": ref, "decided_by": "agent"}
				if c := categories[ref]; c != "" {
					detail["category"] = c
				}
				in.Activity.Emit(trace.Record{Stage: trace.StageDecisionRetry, Outcome: "authorized", Detail: detail})
			}
		}
	}
	if chatReceipt != nil {
		receipt := *chatReceipt
		result.authorized = func() { catalystChatAuthorized(in.Activity, receipt) }
	}
	// A reviewed action or workflow rule binds the original input, even
	// when its scope check skipped the action. Probation never binds.
	result.bindsInput = approved || slices.ContainsFunc(ev.Checks, func(c CatalystActionCheck) bool { return c.Group != "security" && c.RuleUID != "" && !c.probation })
	result.validate = func(ctx context.Context, updated json.RawMessage) bool {
		if ctx.Err() != nil || !ev.current(ctx) || inspection != "" && atrInspectionBasis(ctx, in) != inspection {
			return false
		}
		if p.admitted != nil {
			state, err := constraints.Load(in.Scope)
			if err != nil || p.basis(state) != p.admitted.Basis || !time.Now().Before(p.admitted.Expires) {
				return false
			}
		}
		if approved {
			home, err := devconfig.Home()
			if err != nil {
				return false
			}
			enabled, _, err := settings.AutonomousPolicyCurrent(store.Dir(home))
			if err != nil || enabled != approvalSetting {
				return false
			}
			if route.owner != "" && consumeTransfer == nil {
				released := route.owner
				if chatReceipt != nil && released != settledByOverride {
					released = settledByDeveloper
				}
				if !routeHold(ctx, in, ev, *security, identity.agent, enabled, true).stillAllows(released) {
					return false
				}
			}
		}
		// Core may redact the body of an otherwise ungoverned write.
		input := in.Input
		if len(updated) != 0 {
			if result.bindsInput {
				return false
			}
			input = updated
		}
		return recordDriftDialog(ctx, in.Scope, in.Tool, input, in.ToolUseID) == nil && (consumeTransfer == nil || consumeTransfer(ctx))
	}
	return result
}

// reviewFindings binds every overridable denial of the action to the acting
// agent's review. Each finding has a stable identifier and a category. It
// reports false, so the action must be revised instead, when a denial cannot
// be bound: a check with no identifier, or a security denial that is neither
// a complete match of a bundled ATR rule nor a privacy transfer.
func (p *PersonalWarn) reviewFindings(a TraceActivity, ev CatalystActionEvaluation, security RuntimeATRDecision, inspection string) bool {
	for _, c := range ev.Checks {
		if c.Verdict != catalystDeny {
			continue
		}
		category := "rule"
		revision := ev.Basis + ":" + c.basisMethod() + ":" + strconv.FormatBool(c.Fallback) + ":" + strconv.FormatBool(c.Skipped)
		switch c.Group {
		case "security":
			switch {
			case c.Method == "privacy":
				// The reason names the kind of personal data and the
				// destination, never the value.
				category = "privacy"
				revision += ":" + constraints.TextHash(c.Reason)
			case c.Method == methodSequence:
				// The finding is about the type of an earlier step, so its
				// rule and the checked state identify it.
				category = "security"
			case c.Method == "atr" && security.Final == catalystDeny && security.holdsRule(c.RuleUID):
				category = "security"
				revision += ":" + security.CorpusVersion + ":" + inspection + ":" + security.matchedEvidence(c.RuleUID)
			default:
				return false
			}
		case "goal":
			category = "goal"
		case constraints.SourceSession:
			category = "constraint"
		case constraints.SourceRepo, constraints.SourcePersonal:
		default:
			return false
		}
		if c.RuleUID == "" {
			return false
		}
		p.findings = append(p.findings, personalWarnFinding{a.decisionFindingRef(category, c.RuleUID, ""), category, c.RuleUID, revision})
	}
	return len(p.findings) > 0
}

// unambiguousToolInput reports a native input whose every object has unique
// keys. With a repeated key the provider and the hook may read different
// values, so no choice can be bound to what actually runs.
func unambiguousToolInput(raw json.RawMessage) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if !uniqueKeys(d) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

// uniqueKeys reads one JSON value and reports that no object in it repeats a
// key. The decoder bounds the nesting depth.
func uniqueKeys(d *json.Decoder) bool {
	tok, err := d.Token()
	if err != nil {
		return false
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return true
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			k, err := d.Token()
			key, isKey := k.(string)
			if err != nil || !isKey || seen[key] {
				return false
			}
			seen[key] = true
			if !uniqueKeys(d) {
				return false
			}
		}
	case '[':
		for d.More() {
			if !uniqueKeys(d) {
				return false
			}
		}
	default:
		return false
	}
	_, err = d.Token()
	return err == nil
}

// hardBlockAlternative names one thing the agent can do instead of a hard
// block. None of them asks the developer to approve the action. A correction g
// already names the way forward for its own finding, so only the advice about
// another hold is added to it.
func hardBlockAlternative(checks []CatalystActionCheck, security RuntimeATRDecision, g guidance) string {
	switch {
	case security.Source == "organization_atr":
		return " Your organization's security policy decides this action." + g.or(" Choose an action that does not match the rule, or stop.")
	case security.Source == "atr_unavailable":
		advice := " Split the command into smaller actions that can each be scanned, or stop."
		if g.source == "evaluation_failed" || g.stop {
			advice = ""
		}
		return " The security scan could not cover the whole action." + advice
	}
	for _, c := range checks {
		if c.Verdict != catalystDeny {
			continue
		}
		switch {
		case c.Method == "protection" && c.Group == "goal" && strings.Contains(c.Reason, "declined"):
			return " Do not retry this action. Choose a different approach or stop."
		case c.lookup != "":
			continue
		case c.Method == "protection" && (c.Group == constraints.SourceRepo || c.Group == constraints.SourcePersonal):
			return " Run the action in one repository at a time, with paths that can be read before it runs (no command that writes to a path set by a variable after a cd), or stop."
		case c.Method == "protection" && (c.Group == constraints.SourceSession || c.Group == "goal"):
			return " The session state cannot be read, so no decision or chat answer can be recorded. Stop and report that the session needs recovery: the developer can review it with `openbox session show` and continue with `openbox session recover` in their own terminal."
		case c.Method == "protection" && c.Group == "security":
			return g.or(" Leave OpenBox's own files, settings and helpers alone, and continue the task another way.")
		case c.Method == "runtime":
			return " Retry the same action once; if it is refused again, stop."
		}
	}
	for _, c := range checks {
		if c.lookup != "" {
			return g.or(" Stop and report the unresolved rule check. Keep this action blocked. Do not change the rules or their permissions.")
		}
	}
	return g.or(" Revise the proposed action or stop.")
}

// apply writes the final provider response through its normal writer so the
// reported result and any required-delivery check refer to the actual bytes.
func (g EnforceGate) apply(ctx context.Context, stdout io.Writer, logger *log.Logger, t EnforceTarget, dec decision.Decision, localRedaction bool) ApplyResult {
	c := g.Contract
	if g.catalyst == nil {
		return ApplyDecision(stdout, dec, localRedaction, t.ToolInput(), c)
	}
	d, _ := MapVerdict(dec.Evaluation, c)
	note := ""
	// The agent pays to read every word, so an action with nothing to report
	// gets no text. The local record still says that it was allowed.
	if g.catalyst.reason != nothingToReport {
		note = TraceActivityFrom(ctx).DeliverAgentNotices(AgentNotice{Kind: NoticeNote, Reason: "ALLOW — " + g.catalyst.reason})
	}
	if d == "" && note != "" {
		c = WithContext(c, "PreToolUse", note)
	}
	res := ApplyDecision(stdout, dec, localRedaction, t.ToolInput(), c)
	if res.Refused || res.WriteState != "empty" {
		if res.WriteState != "complete" {
			panic(Fault{Cause: errors.New("could not deliver the Catalyst decision")})
		}
		if out, ok := stdout.(*sessionWarningOutput); ok {
			out.required = true
		}
	}
	if !res.Refused {
		if _, free := contextFree(c); free {
			activity := TraceActivityFrom(ctx)
			queueWarnings(logger, activity.Provider, activity.Correlation.ThreadID, note)
		}
		TraceActivityFrom(ctx).evaluatedLocally("allow", "catalyst", g.catalyst.reason)
	}
	return res
}

// RunReviewed carries a pre-action verdict through the independent final gate.
func (g EnforceGate) RunReviewed(ctx context.Context, logger *log.Logger, stdout io.Writer, t EnforceTarget, review *CatalystReview) ApplyResult {
	if review == nil {
		return g.Run(ctx, logger, stdout, t)
	}
	g.catalyst = review
	if g.Org != nil {
		g.Org.history = review.scope
	}
	g.ValidateProceed = func(ctx context.Context, updated json.RawMessage) bool {
		return (review.matches == nil || review.matches(t)) && review.validate(ctx, updated)
	}
	// Panics and incomplete writes have no confirmed provider disposition.
	outcome := "unavailable"
	defer func() { review.receipt.afterWrite(stdout, outcome) }()
	res := g.Run(ctx, logger, stdout, t)
	switch {
	case res.Refused && res.WriteState == "complete":
		outcome = "blocked"
	case !res.Refused && (res.WriteState == "complete" || res.WriteState == "empty"):
		outcome = "allowed_once"
		if review.remember != nil {
			review.remember(g.Org != nil && g.Org.readsHistory)
		}
		if review.authorized != nil {
			afterProviderWrite(stdout, func(written bool) {
				if written {
					review.authorized()
				}
			})
		}
	}
	return res
}
