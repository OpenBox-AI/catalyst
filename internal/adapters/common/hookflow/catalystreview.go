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
	deny := func(reason string) *CatalystReview {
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
			return deny(catalystResponseAlone)
		}
		if ok && catalystResponsePrefix.MatchString(command) {
			enabled, err := reviewPreference()
			if security.Final != "ALLOW" || security.NonOverridable || err != nil || !enabled {
				clearPersonalWarn(ctx, p, in.Activity)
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
	reason := ev.Reason
	approved := false
	approvalSetting := false
	var inspection string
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
	case ev.Verdict == "DENY":
		enabled, err := reviewPreference()
		// With autonomous judging OFF, the developer can release a hard
		// block once, except organization policy, an unreadable session
		// state and an action already declined: asked in the chat, answered
		// by the explicit form only, and recorded only once the developer
		// confirms it in the out-of-band system prompt. A bundled ATR denial
		// from a partial scan is released as a hard block is. Where this
		// machine has no such prompt, a hard block is not releasable.
		bypass, protection, releasable := catalystChatRoute(ev, *security)
		unconfirmable := err == nil && !enabled && bypass != "" && !CatalystConfirmAvailable()
		if ev.NonOverridable && (err != nil || enabled || !releasable) || unconfirmable {
			if err := p.invalidateInterveningAction(ctx, in.Activity); err != nil {
				return deny(personalWarnClearError)
			}
			if unconfirmable && (!ev.NonOverridable || releasable) {
				reason += " Releasing it would bypass " + bypass + ", which needs the developer's confirmation in a system prompt outside the chat, and this machine has no such prompt OpenBox can use, so it cannot be released from the chat."
			}
			return deny(reason + hardBlockAlternative(ev.Checks, *security))
		}
		if err != nil {
			return deny(reason + " The review setting could not be read. Revise the proposed action or stop.")
		}
		approvalSetting = enabled
		if enabled {
			// An answer given in the chat while autonomous judging was OFF is
			// never honoured after the switch (the release checks the mode
			// too).
			clearCatalystChatGrants(ctx, in.Scope, true)
			// With autonomous judging ON, the acting agent reviews every
			// finding it can be bound to, and revises the action for any
			// other. The main agent's hold is also asked in the chat: an
			// agent that may not approve its own guard asks the developer,
			// which ends its turn, and the developer's explicit "Action N:
			// Allow once" on a later prompt releases the exact retry once.
			if security.Final == catalystDeny && ev.describe && reviewableATR(*security, security.DecidingRule) {
				inspection = atrInspectionBasis(ctx, in)
			}
			bound := p.reviewFindings(in.Activity, ev, *security, inspection) && unambiguousToolInput(in.Input)
			// A decision binds one native call: context reports no thread
			// when the call lacks a thread or a tool call id, since the retry
			// could not then be told from the held attempt.
			thread, _ := p.context(in.Activity)
			if !bound || thread == "" || !ev.current(ctx) {
				if err := p.invalidateInterveningAction(ctx, in.Activity); err != nil {
					return deny(personalWarnClearError)
				}
				note := in.Activity.catalystDenialRefs(reason, ev.Checks)
				switch {
				case thread == "":
					return deny(note + " OpenBox cannot record a decision for this call because the coding agent did not identify the session thread or the tool call. This action cannot be approved. Revise the proposed action or stop.")
				case !bound && security.Final == catalystDeny && security.Coverage != "" && security.Coverage != "complete":
					return deny(note + " The security scan could not cover the whole action, so this finding cannot be approved. Split the command into smaller actions that can each be scanned, or stop.")
				case !bound && security.Final == catalystDeny:
					return deny(note + " This security finding requires a revised action. Revise the proposed action or stop.")
				}
				return deny(note + " Revise the proposed action to address this finding. Catalyst will check the revised attempt.")
			}
			if identity.agent == "" && bypass == "" && releasable {
				action, findings := catalystChatAction(in.Tool, in.Cwd, in.Input), catalystFindingsKey(ev, *security, inspection)
				if receipt, ok := p.takeDeveloperRelease(ctx, in.Activity, in.Tool, in.Input, action, ev.Basis, findings); ok {
					chatReceipt = &receipt
					reason = "The developer allowed this attempt once in the coding-agent chat."
					approved = true
					break
				}
				p.ask = func(s *constraints.State, hold constraints.PersonalWarnDecision) string {
					q := constraints.CatalystQuestion{Action: action, Basis: ev.Basis, Findings: findings, Tool: structuralLabel(in.Tool),
						Summary: catalystChatSummary(in, ev), Held: catalystHeldChecks(ev), Refs: hold.Findings, Thread: thread, Origin: hold.Origin, Autonomous: true}
					asked, ok := constraints.AskCatalyst(s, q, time.Now())
					if !ok {
						return ""
					}
					return asked.Label()
				}
				p.closeAsked = func(s *constraints.State) { constraints.CloseCatalystQuestions(s, action, true, time.Now()) }
				p.origin = func(s constraints.State) string {
					open, _ := constraints.OpenCatalystQuestionFor(s, action, ev.Basis, findings, true)
					return open.Origin
				}
			}
			p.notes = reason
			reviewActivity := in.Activity
			reviewActivity.ContentPrivate = !ev.describe
			res, held := p.apply(ctx, logger, stdout, in.Contract, reviewActivity, in.Tool, in.Input)
			if held {
				in.Activity.AppliedGovernance("deny", "catalyst", res, reason)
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
			case security.Final == catalystDeny:
				reason = "The acting agent reviewed the local security finding and approved this attempt once."
			}
			approved = true
			break
		}
		// Autonomous judging OFF: the developer answers in the coding-agent
		// chat. An Allow once already recorded for exactly this attempt
		// releases it; otherwise the hold becomes a numbered question.
		clearPersonalWarn(ctx, p, in.Activity)
		clearCatalystChatGrants(ctx, in.Scope, false)
		if !unambiguousToolInput(in.Input) {
			return deny(reason + " The action's input repeats a key, so what the developer approves could differ from what runs. Revise the proposed action or stop.")
		}
		if security.Final == catalystDeny && ev.describe && reviewableATR(*security, security.DecidingRule) {
			inspection = atrInspectionBasis(ctx, in)
		}
		action, findings := catalystChatAction(in.Tool, in.Cwd, in.Input), catalystFindingsKey(ev, *security, inspection)
		// The developer answers the main session's question, so only the
		// main agent's retry spends the answer: a sub-agent's identical call
		// is held, and never uses up the Allow once the main agent retries
		// with.
		if identity.agent != "" {
			if state, err := constraints.Load(in.Scope); err == nil && constraints.HasCatalystRelease(state, action, ev.Basis, findings, bypass, false, time.Now()) {
				return deny(reason + " The developer allowed this exact action once for the main agent; a sub-agent's call cannot use that answer. Report back so the main agent runs it, or stop.")
			}
		}
		if identity.agent == "" && ev.current(ctx) {
			if receipt, ok := takeCatalystChatRelease(ctx, in.Scope, action, ev.Basis, findings, bypass, false, nil); ok {
				chatReceipt = &receipt
				reason = "The developer allowed this attempt once in the coding-agent chat."
				if receipt.Bypass != "" {
					reason = "The developer allowed this attempt once in the coding-agent chat, bypassing " + receipt.Bypass + "."
				}
				approved = true
				break
			}
		}
		written, refusal := askCatalystInChat(ctx, logger, stdout, in, ev, *security, bypass, protection, action, findings, reason, identity.agent != "")
		if !written {
			return deny(refusal)
		}
		security.receipt.afterWrite(stdout, "blocked")
		return nil
	default:
		return deny("The local checks did not produce a valid verdict.")
	}
	result := &CatalystReview{reason: reason, receipt: security.receipt}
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
		revision := ev.Basis + ":" + c.Method + ":" + strconv.FormatBool(c.Fallback) + ":" + strconv.FormatBool(c.Skipped)
		switch c.Group {
		case "security":
			switch {
			case c.Method == "privacy":
				// The reason names the kind of personal data and the
				// destination, never the value.
				category = "privacy"
				revision += ":" + constraints.TextHash(c.Reason)
			case c.Method == "atr" && security.Final == catalystDeny && reviewableATR(security, c.RuleUID):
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
		ref := a.decisionFindingRef(category, c.RuleUID, "")
		if c.RuleUID == "" || ref == "" {
			return false
		}
		p.findings = append(p.findings, personalWarnFinding{ref, category, c.RuleUID, revision})
	}
	return len(p.findings) > 0
}

// reviewableATR reports a bundled ATR rule's denial the acting agent may
// review: a blocking match from a scan that covered the whole action. An
// organization rule, an unavailable or incomplete scan, and a protected
// denial stay hard.
func reviewableATR(s RuntimeATRDecision, rule string) bool {
	return !s.NonOverridable && s.Source == "atr" && s.Baseline == catalystDeny && s.Coverage == "complete" &&
		s.DecidingRule != "" && rule == s.DecidingRule && s.CorpusVersion != ""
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
// block. None of them asks the developer to approve the action.
func hardBlockAlternative(checks []CatalystActionCheck, security RuntimeATRDecision) string {
	switch {
	case security.Source == "organization_atr":
		return " Your organization's security policy decides this action. Choose an action that does not match the rule, or stop."
	case security.Source == "atr_unavailable":
		return " The security scan could not cover the whole action. Split the command into smaller actions that can each be scanned, or stop."
	}
	for _, c := range checks {
		if c.Verdict != catalystDeny {
			continue
		}
		switch {
		case c.Method == "extraction":
			return " Wait a few seconds and retry the same action."
		case c.Method == "protection" && c.Group == "goal" && strings.Contains(c.Reason, "declined"):
			return " Do not retry this action. Choose a different approach or stop."
		case c.Method == "protection" && (c.Group == constraints.SourceRepo || c.Group == constraints.SourcePersonal):
			return " Run the action in one repository at a time, with paths that can be read before it runs (no command that writes to a path set by a variable after a cd), or stop."
		case c.Method == "protection" && (c.Group == constraints.SourceSession || c.Group == "goal"):
			return " The session state cannot be read, so no decision or chat answer can be recorded. Stop and report that the session needs recovery: the developer can review it with `openbox session show` and continue with `openbox session recover` in their own terminal."
		case c.Method == "protection" && c.Group == "security":
			return " Leave OpenBox's own files, settings and helpers alone, and continue the task another way."
		case c.Method == "runtime":
			return " Retry the same action once; if it is refused again, stop."
		}
	}
	return " Revise the proposed action or stop."
}

// apply writes the final provider response through its normal writer so the
// reported result and any required-delivery check refer to the actual bytes.
func (g EnforceGate) apply(ctx context.Context, stdout io.Writer, logger *log.Logger, t EnforceTarget, dec decision.Decision, localRedaction bool) ApplyResult {
	c := g.Contract
	if g.catalyst == nil {
		return ApplyDecision(stdout, dec, localRedaction, t.ToolInput(), c)
	}
	d, _ := MapVerdict(dec.Evaluation, c)
	note := TraceActivityFrom(ctx).DeliverAgentNotices(AgentNotice{Kind: NoticeNote, Reason: "ALLOW — " + g.catalyst.reason})
	if d == "" {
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
