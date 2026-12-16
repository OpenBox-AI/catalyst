package hookflow

import (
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
	personalWarnReasonMax  = 320
	personalWarnLimit      = 16
	personalProceed        = "proceed-once"
	personalStop           = "stop"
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
	parts := []string{thread, a.Correlation.ParentID, a.Correlation.TurnID, a.Correlation.LaunchID, p.agent, filepath.Clean(p.cwd), constraints.Canonical(p.cwd), p.permissionMode}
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
			return d.Thread == thread || activity.Correlation.ParentID == "" && thread == activity.SessionID
		})
		return nil
	})
}

// ResetPersonalWarn fences old responses when a session opens, ends or stops.
func ResetPersonalWarn(scope constraints.Scope, a TraceActivity) {
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	clearPersonalWarn(ctx, &PersonalWarn{scope: scope}, a)
}

func (p *PersonalWarn) apply(ctx context.Context, logger *log.Logger, stdout io.Writer, contract OutputContract,
	a TraceActivity, tool string, raw json.RawMessage) (ApplyResult, bool) {
	if p == nil {
		return ApplyResult{}, false
	}
	thread, binding := p.context(a)
	action := constraints.NewAttempt(tool, raw, p.cwd, "").Fingerprint
	if p.catalyst {
		// Preserve the exact native input, including duplicate keys and their order.
		action = constraints.TextHash(tool + "\x00" + string(raw))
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
			basis := personalWarnBasis(*s)
			// A Catalyst decision is keyed by its action context (thread,
			// agent and turn) and exact action, so parallel calls, and
			// sub-agents sharing the thread, each keep their own open hold.
			i := slices.IndexFunc(s.PersonalWarn, func(d constraints.PersonalWarnDecision) bool {
				return d.Thread == thread && (!p.catalyst || d.Action == action && d.Context == binding)
			})
			holds := 1
			if i >= 0 {
				previous := s.PersonalWarn[i]
				matches := previous.Action == action && previous.FindingsKey == findings && previous.Context == binding && previous.Basis == basis
				if matches && previous.Choice == personalProceed && previous.NativeID != a.Correlation.ToolCallID && previous.ResponseID != a.Correlation.ToolCallID {
					admitted = previous
					s.PersonalWarn = slices.Delete(s.PersonalWarn, i, i+1)
					return nil
				}
				if matches && previous.NativeID == a.Correlation.ToolCallID && previous.Choice == "" {
					hold = previous
					return nil
				}
				if matches && previous.Choice == "" {
					holds = previous.Holds + 1
				}
				s.PersonalWarn = slices.Delete(s.PersonalWarn, i, i+1)
			}
			hold = constraints.PersonalWarnDecision{Reference: a.decisionFindingRef("personal-warn", "", a.InvocationID),
				Thread: thread, Context: binding, Basis: basis, Action: action, FindingsKey: findings, Private: a.ContentPrivate,
				NativeID: a.Correlation.ToolCallID, Expires: now.Add(personalWarnLifetime), Holds: holds}
			for _, f := range p.findings {
				if f.ref != "" && !slices.Contains(hold.Findings, f.ref) {
					hold.Findings = append(hold.Findings, f.ref)
				}
			}
			if len(s.PersonalWarn) >= personalWarnLimit {
				s.PersonalWarn = s.PersonalWarn[1:]
			}
			s.PersonalWarn = append(s.PersonalWarn, hold)
			return nil
		})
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
		reason = "DENY — Catalyst held this action. Revise the proposed action, or choose Allow once for this exact attempt. " +
			"Submit one shell call in this directory with a short reason:\n: catalyst-review " + hold.Reference +
			" proceed-once 'short reason'\nUse stop in place of proceed-once to stop. Retry the same action only after OpenBox records Proceed once. " +
			"If you cannot run a shell command, revise the action or stop."
		if hold.Holds >= catalystLoopGuardHolds {
			reason = "DENY — Catalyst has held this exact action " + strconv.Itoa(hold.Holds) + " times with no decision. Retrying it again will not release it. " +
				"Decide now: submit one shell call in this directory with a short reason:\n: catalyst-review " + hold.Reference +
				" proceed-once 'short reason'\nor the same command with stop in place of proceed-once. Then retry the action only if OpenBox recorded Proceed once. " +
				"If you cannot run a shell command, stop."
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
var catalystResponseCommand = regexp.MustCompile(`^:[ \t]+catalyst-review[ \t]+(F-[0-9a-f]{24})[ \t]+(proceed-once|stop)[ \t]+'([^'\r\n]*)'[ \t]*$`)
var catalystResponsePrefix = regexp.MustCompile(`^:[ \t]+catalyst-review(?:[ \t]|$)`)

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
		var valid bool
		ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		_, err := constraints.UpdateCtx(ctx, p.scope, func(s *constraints.State) error {
			if s.Recovery != nil {
				return errors.New("session state unavailable")
			}
			personalWarnPrune(s, time.Now().UTC())
			for i, d := range s.PersonalWarn {
				if d.Reference == fields[1] && d.Thread == thread && d.Context == binding && d.Choice == "" &&
					d.NativeID != a.Correlation.ToolCallID && d.Basis == personalWarnBasis(*s) {
					d.Choice = fields[2]
					d.ResponseID = a.Correlation.ToolCallID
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
