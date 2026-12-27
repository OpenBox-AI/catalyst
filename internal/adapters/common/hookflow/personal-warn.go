package hookflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const (
	personalWarnHoldPrefix = "OpenBox held this action."
	personalWarnClearError = personalWarnHoldPrefix + " The previous decision could not be cleared. Retry this action."
	personalWarnLifetime   = 5 * time.Minute
	// personalWarnOpenLifetime keeps an undecided Catalyst hold across the
	// developer's turns, so a repeated hold keeps its finding and its count.
	// An undecided hold grants nothing.
	personalWarnOpenLifetime = time.Hour
	personalWarnReasonMax    = 320
	personalWarnLimit        = 16
	personalProceed          = "proceed-once"
	personalStop             = "stop"
	// catalystLoopGuardHolds is the number of holds of one exact action in
	// one thread, with no decision, after which the agent is told to decide.
	catalystLoopGuardHolds = 3
)

type personalWarnKey struct{}

// PersonalWarn collects the findings that apply to the current native call.
// It becomes the last gate only after the other checks have run.
type PersonalWarn struct {
	scope                      constraints.Scope
	cwd, agent, permissionMode string
	findings                   []personalWarnFinding
	humanApproval              bool
	admitted                   *constraints.PersonalWarnDecision
	catalyst                   bool
	notes                      string
	// ask records the developer's chat question for a held action inside
	// the hold's own state update, and returns its label ("Action N") for
	// the refusal; "" asks nothing. closeAsked drops that question when the
	// acting agent's own decision releases the action.
	ask        func(*constraints.State, constraints.PersonalWarnDecision) string
	closeAsked func(*constraints.State)
	// origin is the tool call that first held the action, from its open
	// chat question, when no open hold carries it: the action held again
	// after its hold ended keeps the question's findings.
	origin func(constraints.State) string
	asked  string
	// guide returns the correction for the refusal, when there is one.
	guide func() guidance
	// route is who may settle the hold. With developerWhy set only the
	// developer may. It completes "because ...", and question is the sentence
	// that the developer is asked.
	route                  holdRoute
	developerWhy, question string
	// questionsFull is set when no question was recorded because the most
	// questions already wait.
	questionsFull bool
	// elsewhere is how to get the developer's answer when this session keeps
	// no question (PerCallInput.AnswerElsewhere).
	elsewhere string
}

type personalWarnFinding struct {
	ref, category, rule, revision string
}

func WithPersonalWarn(ctx context.Context, scope constraints.Scope, cwd, agent, permissionMode string) (context.Context, *PersonalWarn) {
	p := &PersonalWarn{scope: scope, cwd: cwd, agent: agent, permissionMode: permissionMode}
	return context.WithValue(ctx, personalWarnKey{}, p), p
}

func requirePersonalWarnHumanApproval(ctx context.Context) bool {
	if p, _ := ctx.Value(personalWarnKey{}).(*PersonalWarn); p != nil {
		p.humanApproval = true
		return true
	}
	return false
}

func personalWarnFindingFor(ctx context.Context, a TraceActivity, ref, category, rule, revision string) {
	if p, _ := ctx.Value(personalWarnKey{}).(*PersonalWarn); p != nil {
		p.findings = append(p.findings, personalWarnFinding{ref, category, rule, revision})
		return
	}
	a.decisionFinding(ref, category, rule)
}

// PersonalWarnNotes routes current preflight findings into the native refusal.
// Advisory notes about earlier actions or checks that could not evaluate stay
// on their original delivery path.
func PersonalWarnNotes(ctx context.Context, note string) string {
	p, _ := ctx.Value(personalWarnKey{}).(*PersonalWarn)
	if p == nil || len(p.findings) == 0 {
		return note
	}
	var rest []string
	for part := range strings.SplitSeq(note, "\n\n") {
		matched := slices.ContainsFunc(p.findings, func(f personalWarnFinding) bool {
			return f.ref != "" && strings.Contains(part, "Finding "+f.ref)
		})
		if matched {
			p.notes = JoinNotes(p.notes, part)
		} else {
			rest = append(rest, part)
		}
	}
	return strings.Join(rest, "\n\n")
}

func (p *PersonalWarn) context(a TraceActivity) (thread, binding string) {
	if p == nil || p.scope.Validate() != nil || a.Provider != p.scope.Provider || a.SessionID != p.scope.SessionID || a.SessionRef == "" || !filepath.IsAbs(p.cwd) {
		return "", ""
	}
	thread = correlationID(a.Correlation.ThreadID)
	if thread == "" || correlationID(a.Correlation.ToolCallID) == "" {
		return "", ""
	}
	// The turn is not part of the context: an undecided hold of the same
	// action keeps its identity across the developer's turns, and a
	// decision is bound to its turn separately (PersonalWarnDecision.Turn).
	parts := []string{thread, a.Correlation.ParentID, a.Correlation.LaunchID, p.agent, filepath.Clean(p.cwd), constraints.Canonical(p.cwd), p.permissionMode}
	if p.catalyst {
		parts = append(parts, "catalyst")
	}
	b, _ := json.Marshal(parts)
	return thread, constraints.TextHash(string(b))
}

func personalWarnPrune(s *constraints.State, now time.Time) {
	s.PersonalWarn = slices.DeleteFunc(s.PersonalWarn, func(d constraints.PersonalWarnDecision) bool {
		return !d.Expires.After(now)
	})
}

func clearPersonalWarn(ctx context.Context, p *PersonalWarn, activity TraceActivity) {
	clearPersonalWarnDecisions(ctx, p, activity, false)
}

// clearPersonalWarnDecisions drops the thread's holds, or with keepOpen only
// those with a recorded decision.
func clearPersonalWarnDecisions(ctx context.Context, p *PersonalWarn, activity TraceActivity, keepOpen bool) {
	if p == nil || p.scope.Validate() != nil {
		return
	}
	thread := correlationID(activity.Correlation.ThreadID)
	if thread == "" {
		return
	}
	s, err := constraints.Load(p.scope)
	if err != nil || len(s.PersonalWarn) == 0 {
		return
	}
	_, _ = constraints.UpdateCtx(ctx, p.scope, func(s *constraints.State) error {
		s.PersonalWarn = slices.DeleteFunc(s.PersonalWarn, func(d constraints.PersonalWarnDecision) bool {
			return (d.Thread == thread || activity.Correlation.ParentID == "" && thread == activity.SessionID) && (!keepOpen || d.Choice != "")
		})
		return nil
	})
}

// ResetPersonalWarn fences old responses when a session opens, ends or
// stops. At the end of a turn (turnEnd) an undecided hold stays: it grants
// nothing, and keeps the held action's finding and hold count for its retry
// in the developer's next turn.
func ResetPersonalWarn(scope constraints.Scope, a TraceActivity, turnEnd bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	clearPersonalWarnDecisions(ctx, &PersonalWarn{scope: scope}, a, turnEnd)
}

func (p *PersonalWarn) apply(ctx context.Context, logger *log.Logger, stdout io.Writer, contract OutputContract,
	a TraceActivity, tool string, raw json.RawMessage) (ApplyResult, bool) {
	if p == nil {
		return ApplyResult{}, false
	}
	thread, binding := p.context(a)
	action := constraints.NewAttempt(tool, raw, p.cwd, "").Fingerprint
	if p.catalyst {
		// The native input without the words that only describe a command.
		action = constraints.TextHash(tool + "\x00" + string(undescribedInput(tool, raw)))
	}
	if len(p.findings) == 0 {
		if err := p.invalidateInterveningAction(ctx, a); err != nil {
			return writePersonalWarnDeny(logger, stdout, contract, personalWarnClearError), true
		}
		return ApplyResult{}, false
	}
	keys := make([]string, 0, len(p.findings))
	for _, f := range p.findings {
		parts, _ := json.Marshal([]string{f.category, f.rule, f.revision})
		keys = append(keys, string(parts))
	}
	slices.Sort(keys)
	findings := constraints.TextHash(strings.Join(slices.Compact(keys), "\n"))
	var hold, admitted constraints.PersonalWarnDecision
	var err error
	if binding == "" || !json.Valid(raw) {
		err = p.invalidateInterveningAction(ctx, a)
	} else {
		ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		_, err = constraints.UpdateCtx(ctx, p.scope, func(s *constraints.State) error {
			if s.Recovery != nil {
				return errors.New("session state unavailable")
			}
			now := time.Now().UTC()
			personalWarnPrune(s, now)
			basis := p.basis(*s)
			p.asked, p.questionsFull = "", false
			// A Catalyst decision is keyed by its action context (thread,
			// agent and directory) and exact action, so parallel calls, and
			// sub-agents sharing the thread, each keep their own open hold.
			i := slices.IndexFunc(s.PersonalWarn, func(d constraints.PersonalWarnDecision) bool {
				return d.Thread == thread && (!p.catalyst || d.Action == action && d.Context == binding)
			})
			holds, origin, reference, renewed := 1, correlationID(a.Correlation.ToolCallID), "", false
			if i >= 0 {
				previous := s.PersonalWarn[i]
				matches := previous.Action == action && previous.FindingsKey == findings && previous.Context == binding && previous.Basis == basis
				// The acting agent's Proceed once releases a retry only in
				// the turn it was recorded in.
				if matches && p.developerWhy == "" && previous.Choice == personalProceed && previous.NativeID != a.Correlation.ToolCallID && previous.ResponseID != a.Correlation.ToolCallID &&
					(!p.catalyst || previous.Turn == a.Correlation.TurnID) {
					admitted = previous
					s.PersonalWarn = slices.Delete(s.PersonalWarn, i, i+1)
					if p.closeAsked != nil {
						p.closeAsked(s)
					}
					return nil
				}
				if matches && previous.NativeID == a.Correlation.ToolCallID && previous.Choice == "" {
					hold = previous
					hold.Route = string(p.route.owner)
					s.PersonalWarn[i] = hold
					if p.ask != nil {
						p.asked = p.ask(s, hold)
					}
					return nil
				}
				renewed = previous.Basis != basis
				if matches && previous.Choice == "" {
					holds = previous.Holds + 1
					// One held action keeps one reference and one set of
					// findings until it is decided.
					if p.catalyst && previous.Origin != "" {
						origin, reference = previous.Origin, previous.Reference
					}
				}
				s.PersonalWarn = slices.Delete(s.PersonalWarn, i, i+1)
			}
			// After a new instruction the agent's hold starts over, also when
			// the developer's question about the action stays open.
			if p.catalyst && reference == "" && !renewed && p.origin != nil {
				origin = cmp.Or(p.origin(*s), origin)
			}
			expires := now.Add(personalWarnLifetime)
			if p.catalyst {
				expires = now.Add(personalWarnOpenLifetime)
				if reference == "" {
					reference = a.decisionFindingRefAt(origin, "personal-warn", "", "")
				}
			} else {
				reference = a.decisionFindingRef("personal-warn", "", a.InvocationID)
			}
			hold = constraints.PersonalWarnDecision{Reference: reference,
				Thread: thread, Context: binding, Basis: basis, Action: action, FindingsKey: findings, Private: a.ContentPrivate,
				NativeID: a.Correlation.ToolCallID, Expires: expires, Holds: holds}
			if p.catalyst {
				hold.Origin = origin
				hold.Route = string(p.route.owner)
			}
			for _, ref := range p.refsAt(a, hold.Origin) {
				if ref != "" && !slices.Contains(hold.Findings, ref) {
					hold.Findings = append(hold.Findings, ref)
				}
			}
			if len(s.PersonalWarn) >= personalWarnLimit {
				s.PersonalWarn = s.PersonalWarn[1:]
			}
			s.PersonalWarn = append(s.PersonalWarn, hold)
			if p.ask != nil {
				p.asked = p.ask(s, hold)
			}
			return nil
		})
	}
	if err == nil && (hold.Reference != "" || admitted.Reference != "") {
		refs := p.refsAt(a, cmp.Or(admitted.Origin, hold.Origin))
		for i := range p.findings {
			p.findings[i].ref = refs[i]
		}
	}
	if err == nil && admitted.Reference != "" {
		p.admitted = &admitted
		if p.catalyst {
			return ApplyResult{}, false
		}
		for _, ref := range admitted.Findings {
			a.Emit(trace.Record{Stage: trace.StageDecisionRetry, Outcome: "admitted", Detail: map[string]any{"finding_ref": ref}})
		}
		return ApplyResult{}, false
	}
	if err != nil || hold.Reference == "" {
		p.asked = "" // the question was not saved
		reason := personalWarnHoldPrefix + " A retry cannot be authorized because its session identity or decision state is unavailable."
		if p.notes != "" {
			reason += "\n\n" + TruncateBytes(redact(p.notes), 1000)
		}
		return writePersonalWarnDeny(logger, stdout, contract, reason), true
	}

	for _, f := range p.findings {
		if !slices.Contains(hold.Findings, f.ref) {
			continue
		}
		mode := "warn"
		detail := map[string]any{"finding_ref": f.ref, "category": f.category, "rule_id": structuralLabel(f.rule), "decision_required": true}
		if f.category == "privacy" {
			// Decision history and the timeline read security holds; the
			// check names the privacy transfer within them.
			detail["category"], detail["check"] = "security", "privacy"
		}
		if p.catalyst {
			mode, detail["source"] = "block", "catalyst"
		}
		detail["mode"] = mode
		r := a.Record(trace.Record{Stage: trace.StageDecisionFinding, Outcome: mode, Detail: detail})
		if p.catalyst {
			field := trace.ContentField{State: "not_recorded"}
			if !a.ContentPrivate {
				capture, err := devconfig.ResolveContentCaptureFor(a.Provider)
				if err == nil && capture {
					field = trace.CaptureField(TruncateBytes(redact(p.notes), 1000), true, true)
				}
			}
			r.Detail["content"] = map[string]trace.ContentField{"reason": field}
			r.Activity.Content = map[string]trace.ContentAvailability{"reason": field.Availability()}
		}
		trace.Emit(r)
	}
	reason := personalWarnHoldPrefix + " Choose Proceed once or Stop and give a short reason. Submit one shell call in this directory:\n" +
		"openbox session warn-decision " + hold.Reference + " proceed-once 'short reason'\n" +
		"Use stop in place of proceed-once to stop. Retry the same action only after OpenBox records Proceed once."
	if p.catalyst {
		opening, choice := "DENY — Catalyst held this action. ", "Revise the proposed action"
		if p.guide != nil && hold.Holds < catalystLoopGuardHolds {
			if g := p.guide(); g.lead != "" {
				opening = "DENY — Catalyst held this action.\n" + g.lead
				if g.stop {
					choice = "Stop"
				}
			}
		}
		reason = opening + choice + ", or choose Allow once for this exact attempt. " +
			"Send this line, with a short reason, as the entire shell command with nothing before or after it, because OpenBox reads it before the shell runs:\n: catalyst-review " + hold.Reference +
			" proceed-once 'short reason'\nUse stop in place of proceed-once to stop. Retry the same action only after OpenBox records Proceed once. " +
			"If you cannot run a shell command, revise the action or stop."
		if hold.Holds >= catalystLoopGuardHolds {
			reason = "DENY — Catalyst has held this exact action " + strconv.Itoa(hold.Holds) + " times with no decision. Retrying it again will not release it. " +
				"Decide now: send this line, with a short reason, as the entire shell command with nothing before or after it:\n: catalyst-review " + hold.Reference +
				" proceed-once 'short reason'\nor the same line with stop in place of proceed-once. Then retry the action only if OpenBox recorded Proceed once. " +
				"If you cannot run a shell command, stop."
		}
		if p.asked != "" {
			reason += "\n" + catalystDeveloperRoute(p.asked)
		} else if p.elsewhere != "" {
			reason += "\nIf you may not approve this yourself, do not ask for approval here: this session cannot take the developer's answer. " + p.elsewhere
		}
		if p.developerWhy != "" {
			reason = opening + p.route.developerOnly(p.developerWhy, p.asked, p.question)
			if p.questionsFull {
				reason = opening + strings.TrimSpace(catalystFullText(false))
			}
		}
	}
	if rules := personalWarnRules(p.findings); rules != "" {
		reason += "\nFindings: " + rules + "."
	}
	for _, ref := range hold.Findings {
		reason += "\nFinding " + ref + "."
	}
	if p.notes != "" {
		reason += "\n\n" + TruncateBytes(redact(p.notes), 1000)
	}
	return writePersonalWarnDeny(logger, stdout, contract, reason), true
}

// An intervening action ends the decision window, even if the new action
// has no warning. The reserved response reaches RouteResponse before this
// check and is the only operation that keeps the window open.
//
// A Catalyst hold is keyed by action context and exact action, so a parallel
// call leaves the other calls' open holds in place. Only a decision the same
// agent already recorded in the same context is closed: Proceed once covers
// that agent's next attempt of the action, never one made after its other
// work. Another agent's work in the thread is not this agent's intervening
// action.
func (p *PersonalWarn) invalidateInterveningAction(ctx context.Context, activity TraceActivity) error {
	thread := correlationID(activity.Correlation.ThreadID)
	if thread == "" || p.scope.Validate() != nil {
		return nil
	}
	matches := func(d constraints.PersonalWarnDecision) bool { return d.Thread == thread }
	if p.catalyst {
		_, binding := p.context(activity)
		if binding == "" {
			return nil
		}
		matches = func(d constraints.PersonalWarnDecision) bool {
			return d.Thread == thread && d.Context == binding && d.Choice != ""
		}
	}
	current, err := constraints.Load(p.scope)
	if err != nil || !slices.ContainsFunc(current.PersonalWarn, matches) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	_, err = constraints.UpdateCtx(ctx, p.scope, func(s *constraints.State) error {
		s.PersonalWarn = slices.DeleteFunc(s.PersonalWarn, matches)
		return nil
	})
	return err
}

func personalWarnBasis(s constraints.State) string {
	return constraints.DecisionBasis(s) + ":" + s.DesktopTurnNonce
}

// basis is what a decision is bound to besides its exact action. A Catalyst
// decision is bound to the session's decision basis only: the desktop turn
// nonce changes with every prompt, and the turn is bound separately
// (PersonalWarnDecision.Turn), so an undecided hold keeps its identity
// across turns that no new instruction opened.
func (p *PersonalWarn) basis(s constraints.State) string {
	if p.catalyst {
		return constraints.DecisionBasis(s)
	}
	return personalWarnBasis(s)
}

// refsAt are the findings' references as reported for the held action whose
// first hold was the tool call origin, in p.findings order. A Catalyst hold
// keeps them while the action stays undecided.
func (p *PersonalWarn) refsAt(a TraceActivity, origin string) []string {
	refs := make([]string, len(p.findings))
	for i, f := range p.findings {
		refs[i] = f.ref
		if p.catalyst && origin != "" && f.ref != "" {
			refs[i] = a.decisionFindingRefAt(origin, f.category, f.rule, "")
		}
	}
	return refs
}

func personalWarnRules(findings []personalWarnFinding) string {
	labels := make([]string, 0, len(findings))
	for _, f := range findings {
		if label := structuralLabel(f.rule); label != "" && !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	return TruncateBytes(strings.Join(labels, ", "), 450)
}

func writePersonalWarnDeny(logger *log.Logger, stdout io.Writer, contract OutputContract, reason string) ApplyResult {
	r := ApplyResult{Refused: true}
	line, applied := contract.Render(DecisionDeny, reason, nil)
	if len(line) > 0 {
		n, err := stdout.Write(append(line, '\n'))
		r.WriteState, r.BytesExpected, r.BytesWritten = applicationWrite(len(line)+1, n, err)
		r.Decision, r.Emitted = applied, r.WriteState == "complete"
	}
	if out, ok := stdout.(*sessionWarningOutput); ok {
		out.required = true
	}
	if !r.Emitted {
		err := errors.New("could not deliver the Personal Warn refusal")
		logger.Print(err)
		panic(Fault{Cause: err})
	}
	return r
}

// The response is a reserved single native shell call that the hook consumes.
// Delimiting it strictly means compound commands remain ordinary tool actions.
// The shell itself never receives a recognized response command.
var personalWarnCommand = regexp.MustCompile(`^openbox[ \t]+session[ \t]+warn-decision(?:[ \t]+(F-[0-9a-f]{24})[ \t]+(proceed-once|stop)[ \t]+'([^'\r\n]*)')?[ \t]*$`)
var personalWarnPrefix = regexp.MustCompile(`^openbox[ \t]+session[ \t]+warn-decision(?:[ \t]|$)`)

// A shell no-op carries the Catalyst response. It is never dispatched.
var catalystResponseCommand = regexp.MustCompile(`^[ \t]*:[ \t]+catalyst-review[ \t]+(F-[0-9a-f]{24})[ \t]+(proceed-once|stop)[ \t]+'([^'\r\n]*)'[ \t]*$`)
var catalystResponsePrefix = regexp.MustCompile(`^[ \t]*:[ \t]+catalyst-review(?:[ \t]|$)`)

// catalystResponseAlone is what an agent is told when its response is not
// the whole command. The hook reads the response before the shell sees it,
// so anything around it would run without recording a decision.
const catalystResponseAlone = "A catalyst-review response must be sent alone, as the entire shell command, with nothing before or after it (no cd, &&, ;, pipe, redirect or subshell): OpenBox reads it before the shell runs. Nothing was recorded and nothing ran. Send the response line exactly as the refusal gave it."

// catalystEmbeddedResponse reports a shell command that carries a Catalyst
// response anywhere but as the whole command: after `&&`, `;` or a pipe,
// with a redirect, inside a subshell or a nested script. Such a command is
// refused whole and never run. A command that cannot be parsed counts when
// a parsed part is a response or its text holds a response to a finding,
// so the agent resends the response alone. A response sent alone, well
// formed or not, is RouteResponse's.
func catalystEmbeddedResponse(command string) bool {
	if catalystResponseCommand.MatchString(command) || !strings.Contains(command, "catalyst-review") {
		return false
	}
	parsed := shellcmd.Parse(command, "", "")
	found := slices.ContainsFunc(parsed.Calls, func(c shellcmd.Call) bool {
		return len(c.Argv) > 1 && c.Argv[0] == ":" && c.Argv[1] == "catalyst-review"
	})
	if parsed.Unavailable {
		return found || catalystResponseText.MatchString(command)
	}
	alone := len(parsed.Calls) == 1 && len(parsed.Calls[0].Redirects) == 0 && len(parsed.Calls[0].Wrappers) == 0 && catalystResponsePrefix.MatchString(command)
	return found && !alone
}

// catalystResponseText finds a response to a finding inside text the shell
// parser could not read.
var catalystResponseText = regexp.MustCompile(`:[ \t]+catalyst-review[ \t]+F-[0-9a-f]{24}`)

// privateResponse reports a command whose text is an agent's response to a
// hold, alone or embedded: its reason is never traced.
func privateResponse(command string) bool {
	return personalWarnPrefix.MatchString(command) || catalystResponsePrefix.MatchString(command) || catalystEmbeddedResponse(command)
}

func (p *PersonalWarn) RouteResponse(ctx context.Context, logger *log.Logger, stdout io.Writer, contract OutputContract,
	a TraceActivity, tool string, raw json.RawMessage, redactFn func(string) string, withheld bool) bool {
	if p == nil || !observedShell(tool) {
		return false
	}
	command, ok := shellcmd.FromToolInput(raw)
	prefix, pattern := personalWarnPrefix, personalWarnCommand
	if p.catalyst {
		prefix, pattern = catalystResponsePrefix, catalystResponseCommand
	}
	if !ok || !prefix.MatchString(command) {
		return false
	}
	fields := pattern.FindStringSubmatch(command)
	if fields == nil && !p.catalyst {
		parsed := shellcmd.Parse(command, p.cwd, "")
		if len(parsed.Calls) != 1 || parsed.Unavailable || len(parsed.Calls[0].Redirects) != 0 {
			return false
		}
	}
	reason := ""
	if len(fields) == 4 {
		reason = strings.TrimSpace(fields[3])
	}
	message := "OpenBox rejected the decision. Use the exact command from the warning and include a short reason."
	thread, binding := p.context(a)
	if len(fields) == 4 && len(reason) > 0 && len(reason) <= personalWarnReasonMax && utf8.ValidString(reason) && !strings.ContainsFunc(reason, unicode.IsControl) && binding != "" {
		var answered constraints.PersonalWarnDecision
		var valid, notAgents bool
		ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		_, err := constraints.UpdateCtx(ctx, p.scope, func(s *constraints.State) error {
			if s.Recovery != nil {
				return errors.New("session state unavailable")
			}
			personalWarnPrune(s, time.Now().UTC())
			for i, d := range s.PersonalWarn {
				if d.Reference == fields[1] && d.Thread == thread && d.Context == binding && d.Choice == "" &&
					d.NativeID != a.Correlation.ToolCallID && d.Basis == p.basis(*s) {
					// A hold with no recorded route may be the developer's.
					// Its retry finds out, and records the route.
					if p.catalyst && (d.Route == string(settledByDeveloper) || devconfig.GuidedRouting() && d.Route != string(settledByAgent)) {
						notAgents = true
						break
					}
					d.Choice = fields[2]
					d.ResponseID = a.Correlation.ToolCallID
					d.Turn = a.Correlation.TurnID
					d.Expires = time.Now().UTC().Add(personalWarnLifetime)
					ack := "OpenBox recorded Stop. The held action has no permission to run."
					if d.Choice == personalProceed {
						ack = "OpenBox recorded Proceed once. You may retry the same action once in this context."
					}
					// The native refusal is written while the transition is
					// locked. A partial/failed write aborts the state mutation.
					applied := writePersonalWarnDeny(logger, stdout, contract, ack)
					if output, ok := stdout.(*sessionWarningOutput); ok {
						// Commit only after the receiver got the complete native refusal.
						// A failed required delivery raises Fault and aborts the update.
						output.finish()
					}
					a.AppliedGovernance("consumed", "personal_warn", applied)
					s.PersonalWarn[i] = d
					answered, valid = d, true
					break
				}
			}
			return nil
		})
		message = "OpenBox rejected the decision. The warning is expired, answered, or belongs to a different action context."
		if notAgents {
			message = "OpenBox rejected the decision. Nothing was recorded and nothing was released, because this hold is not yours to approve. Retry the action once to see who can."
		}
		if err != nil && valid {
			failure := errors.New("OpenBox could not save the decision. The held action has no permission to run.")
			logger.Print(failure)
			panic(Fault{Cause: failure})
		}
		if err == nil && valid {
			outcome := "agent_stopped"
			if answered.Choice == personalProceed {
				outcome = "agent_proceed_once"
			}
			capture, captureErr := devconfig.ResolveContentCaptureFor(a.Provider)
			field := trace.ContentField{State: "not_recorded"}
			if captureErr == nil && capture && !answered.Private && !a.ContentPrivate && !withheld {
				field = trace.CaptureField(TruncateBytes(redact(RedactWith(redactFn, reason)), personalWarnReasonMax), true, true)
			}
			for _, ref := range answered.Findings {
				r := a.Record(trace.Record{Stage: trace.StageDecisionResponse, Outcome: outcome,
					Detail: map[string]any{"finding_ref": ref, "content": map[string]trace.ContentField{"reason": field}}})
				r.Activity.Content = map[string]trace.ContentAvailability{"reason": field.Availability()}
				trace.Emit(r)
			}
			return true
		}
	}
	a.AppliedGovernance("consumed", "personal_warn", writePersonalWarnDeny(logger, stdout, contract, message))
	return true
}
