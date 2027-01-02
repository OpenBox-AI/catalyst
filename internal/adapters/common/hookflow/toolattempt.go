package hookflow

import (
	"context"
	"encoding/json"
	"log"
	"path/filepath"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type toolIdentity struct {
	thread string
	agent  string
}

// WithProviderToolIdentity preserves the native agent and thread even when
// the provider maps the call into a parent session's goal scope.
func WithProviderToolIdentity(ctx context.Context, thread, agent string) context.Context {
	return context.WithValue(ctx, toolIdentity{}, toolIdentity{thread: thread, agent: agent})
}

type toolReservation struct {
	scope       constraints.Scope
	key         string
	owner       string
	fingerprint string
}

func nativeToolKey(scope constraints.Scope, thread, agent, toolUseID string) string {
	if toolUseID == "" {
		return ""
	}
	if thread == "" {
		thread = scope.SessionID
	}
	parts, _ := json.Marshal([]string{scope.Key(), thread, agent, toolUseID})
	return constraints.TextHash(string(parts))
}

func toolReservationFor(ctx context.Context, scope constraints.Scope, attempt constraints.Attempt, toolUseID string) toolReservation {
	identity, _ := ctx.Value(toolIdentity{}).(toolIdentity)
	activity := TraceActivityFrom(ctx)
	if identity.thread == "" {
		identity.thread = activity.Correlation.ThreadID
	}
	key := nativeToolKey(scope, identity.thread, identity.agent, toolUseID)
	owner := activity.InvocationID
	if owner == "" {
		owner = constraints.NewUID()
	}
	if key == "" {
		// Without native identity this can reserve state, but a later
		// result cannot claim the reservation.
		key = constraints.TextHash(owner)
	}
	return toolReservation{scope, key, owner, attempt.Fingerprint}
}

func (r toolReservation) propose(s *constraints.State) (constraints.ToolAttempt, error) {
	return constraints.ProposeToolAttempt(s, r.key, r.owner, r.fingerprint)
}

func (r toolReservation) settle(logger *log.Logger, phase constraints.AttemptPhase) {
	if r.key == "" || phase == "" {
		return
	}
	if _, err := constraints.Update(r.scope, func(s *constraints.State) error {
		if r.scope.RuleDecisionsOnly {
			if phase == constraints.AttemptRefused {
				constraints.SettleAskReservation(s, r.key, r.fingerprint)
			}
		} else {
			constraints.SettleToolResponse(s, r.key, r.owner, r.fingerprint, phase, time.Now().UTC())
		}
		return nil
	}); err != nil {
		logger.Printf("local constraints: record tool authorization: %v", err)
		return
	}
	trace.Emit(trace.Record{Provider: r.scope.Provider, SessionID: r.scope.SessionID, Stage: "goal.tool_authorization", Outcome: string(phase)})
}

// ObserveGoalToolResult accepts structural evidence supplied by the native
// adapter. An unmatched event cannot release a reservation.
func ObserveGoalToolResult(logger *log.Logger, scope constraints.Scope, activity TraceActivity, thread, agent, cwd, tool, toolUseID string,
	input json.RawMessage, refused bool, paths []string, complete bool) {
	observeGoalToolResult(logger, scope, activity, thread, agent, cwd, tool, toolUseID, input, refused, false, paths, complete, nil, nil)
}

func stagedShellID(ctx context.Context, scope constraints.Scope, toolUseID string) string {
	identity, _ := ctx.Value(toolIdentity{}).(toolIdentity)
	if identity.thread == "" {
		identity.thread = TraceActivityFrom(ctx).Correlation.ThreadID
	}
	return nativeToolKey(scope, identity.thread, identity.agent, toolUseID)
}

// ObserveWorktreeToolResult evaluates the closed windows and returns the agent's immediate context.
func ObserveWorktreeToolResult(effect WorktreeEffect, logger *log.Logger, activity TraceActivity, t WorktreeTool,
	ruleScope constraints.Scope, rules []orgconstraints.Rule, refused bool, paths []string, complete bool, gate *OrgGate) WorktreeEffect {
	record := func(e *WorktreeEffect) {
		e.independentJudgement = len(effect.Additional) > 0
		if e.Window != nil {
			if gate == nil {
				gate = &OrgGate{Scope: t.Scope, Cwd: t.Cwd}
			}
			prior := rules
			if _, local := gate.Source.(localcore.FileSource); local {
				prior = nil
			}
			e.sets = loadWindowRuleSets(t.Scope.Checkout, e.Window.Checkout, prior, gate.catalystRulesAt)
		}
		e.record(logger, t.Scope, activity, t, rules)
	}
	record(&effect)
	for i := range effect.Additional {
		e := &effect.Additional[i]
		record(e)
		if !refused && e.Window != nil && len(e.Changes) > 0 {
			queueToolJudgement(logger, ruleScope, t.Cwd, t.Tool, t.Input, t.ID, t.Thread, t.Agent, e, rules)
		}
		effect.Findings = append(effect.Findings, e.Findings...)
		effect.Gaps = append(effect.Gaps, e.Gaps...)
	}
	// A measured window cannot identify which process wrote a path. Leave
	// the preflight reservation unresolved unless native evidence settled it.
	observeGoalToolResult(logger, ruleScope, activity, t.Thread, t.Agent, t.Cwd, t.Tool, t.ID, t.Input, refused, t.Failed, paths, complete, &effect, rules)
	return effect
}

func observeGoalToolResult(logger *log.Logger, scope constraints.Scope, activity TraceActivity, thread, agent, cwd, tool, toolUseID string,
	input json.RawMessage, refused, failed bool, paths []string, complete bool, effect *WorktreeEffect, rules []orgconstraints.Rule) {
	if !localConstraintsOn() || scope.SessionID == "" || len(input) == 0 {
		return
	}
	if !refused {
		queueToolJudgement(logger, scope, cwd, tool, input, toolUseID, thread, agent, effect, rules)
	}
	key := nativeToolKey(scope, thread, agent, toolUseID)
	if key == "" {
		return
	}
	fp := constraints.NewAttempt(tool, input, cwd, toolUseID).Fingerprint
	var phase constraints.AttemptPhase
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		constraints.FinishCall(s, toolUseID, refused, failed)
		if refused {
			constraints.DropRuleChecks(s, toolUseID)
		}
		if scope.RuleDecisionsOnly {
			constraints.SettleAskReservation(s, key, fp)
			return nil
		}
		settleSteps(s, scope, toolUseID, refused)
		before, matched := s.ToolAttempts[key]
		if !matched || before.Fingerprint != fp {
			return nil
		}
		// An explicit refusal or native file result can settle an opportunity
		// without a shell observation window. Never infer success from input.
		if before.Segment == s.Drift.Segment && before.Revision == s.EffectiveGoal().Revision && before.PromptRevision == s.PromptRevision && (effect == nil || effect.Outcome == "") {
			if refused && !before.Dispatched {
				settleProposals(s, toolUseID, scope.Checkout, nil, rules)
			} else if !refused && complete && len(paths) > 0 && !before.Unknown && len(before.Paths) > 0 && !slices.ContainsFunc(before.Paths, func(p string) bool { return !slices.Contains(paths, p) }) {
				settleProposals(s, toolUseID, scope.Checkout, paths, rules)
			}
		}
		constraints.ObserveToolAttempt(s, key, fp, refused, paths, complete, time.Now().UTC())
		if after, pending := s.ToolAttempts[key]; pending {
			phase = after.Phase
		} else if refused {
			phase = constraints.AttemptRefused
		} else {
			phase = constraints.AttemptConfirmed
		}
		return nil
	}); err != nil {
		logger.Printf("local constraints: record provider tool outcome: %v", err)
	} else if phase != "" {
		activity.Emit(trace.Record{Stage: "goal.tool_effect", Outcome: string(phase), Detail: map[string]any{"effect_paths": len(paths)}})
	}
}

func responsePhase(res ApplyResult) constraints.AttemptPhase {
	switch {
	case res.Refused && res.WriteState == "complete" && (res.Decision == DecisionDeny || res.Decision == DecisionHalt):
		return constraints.AttemptRefused
	case !res.Refused && res.Decision == "" && !res.Redacted && (res.WriteState == "empty" || res.WriteState == "complete"):
		return constraints.AttemptAuthorized
	default:
		return constraints.AttemptUnresolved
	}
}

func denialPhase(written bool) constraints.AttemptPhase {
	if written {
		return constraints.AttemptRefused
	}
	return constraints.AttemptUnresolved
}

// WrittenFileEffect reads the native success response for a single-file tool.
// A file path alone is insufficient, since a provider can echo an input path
// in a failure. Adapters call this only for their documented result contracts.
func WrittenFileEffect(body json.RawMessage) []string {
	var result struct {
		Path  string          `json:"filePath"`
		Type  string          `json:"type"`
		Patch json.RawMessage `json:"structuredPatch"`
	}
	if json.Unmarshal(body, &result) != nil || !filepath.IsAbs(result.Path) {
		return nil
	}
	if result.Type != "create" && result.Type != "update" && (len(result.Patch) == 0 || result.Patch[0] != '[') {
		return nil
	}
	return []string{constraints.Canonical(result.Path)}
}

// ValidateGoalProceed takes the last decision point before the hook writes
// an allow. An approval bound to the original input cannot authorize a
// downstream rewrite. A provider result can still report an unresolved
// action if the response was not delivered or the host used other input.
func ValidateGoalProceed(local LocalGateResult, perCall PerCallResult) func(context.Context, json.RawMessage) bool {
	reservation := local.reservation
	if reservation.key == "" {
		reservation = perCall.reservation
	}
	if reservation.key == "" && perCall.finalCheck == nil && local.desktopClaim == nil && perCall.desktopClaim == nil {
		return nil
	}
	scope := reservation.scope
	if scope.SessionID == "" {
		scope = perCall.checkScope
	}
	return func(ctx context.Context, updated json.RawMessage) bool {
		if len(perCall.autonomous) > 0 && len(updated) > 0 && constraints.NewAttempt(perCall.autoTool, updated, perCall.autoCwd, perCall.autoToolUseID).Fingerprint != perCall.autoInput {
			perCall.invalidateAdjudication("action changed")
			return false
		}
		_, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
			if !local.desktopClaim.matchesState(*s) || !perCall.desktopClaim.matchesState(*s) {
				return constraints.ErrAttemptUnavailable
			}
			if perCall.finalCheck != nil && (perCall.checkScope != scope || !perCall.finalCheck(*s)) {
				return constraints.ErrAttemptUnavailable
			}
			if reservation.key == "" {
				return nil
			}
			if scope.RuleDecisionsOnly {
				if len(updated) > 0 || !constraints.HasAskReservation(*s, reservation.key, reservation.fingerprint) {
					return constraints.ErrAttemptUnavailable
				}
				return nil
			}
			if _, ok := s.ToolAttempts[reservation.key]; !ok {
				return constraints.ErrAttemptUnavailable
			}
			a, err := reservation.propose(s)
			if err != nil {
				return err
			}
			if local.finalBasis != "" {
				current := *s
				if local.snapshotSelection == (lms.Selection{}) {
					current.Selection = lms.Selection{}
				}
				if constraints.DecisionBasis(current) != local.finalBasis {
					return constraints.ErrAttemptUnavailable
				}
			}
			if len(updated) > 0 && (len(a.DriftGrants)+len(a.AskGrants) > 0 || local.GoalApproval != nil || perCall.desktopClaim != nil) {
				return constraints.ErrAttemptUnavailable
			}
			return nil
		})
		ok := err == nil && local.desktopClaim.current(ctx) && perCall.desktopClaim.current(ctx)
		if !ok && len(perCall.autonomous) > 0 {
			perCall.invalidateAdjudication("rule, goal, or checker changed")
		}
		return ok
	}
}

// MarkMissingGoalToolResults reports missing completion evidence at a
// lifecycle boundary without attributing it to a refusal or releasing budget.
func MarkMissingGoalToolResults(ctx context.Context, logger *log.Logger, scope constraints.Scope, activity TraceActivity) {
	if !localConstraintsOn() || scope.SessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	n := 0
	if _, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		for key, attempt := range s.ToolAttempts {
			if attempt.Phase == constraints.AttemptAuthorized {
				attempt.Phase = constraints.AttemptUnresolved
				constraints.PutToolAttempt(s, key, attempt)
				n++
			}
		}
		return nil
	}); err != nil {
		logger.Printf("local constraints: mark missing tool outcomes: %v", err)
	} else if n > 0 {
		activity.Emit(trace.Record{Stage: "goal.tool_effect", Outcome: "missing_provider_outcome", Detail: map[string]any{"attempts": n}})
	}
}

// queueToolJudgement queues the goal and judged-rule judgement PreToolUse
// staged for a call that ran, and starts the session's detached judge when
// none is running. Nothing waits for it: the next PreToolUse delivers the
// verdict.
func queueToolJudgement(logger *log.Logger, scope constraints.Scope, cwd, tool string, input json.RawMessage, toolUseID, thread, agent string, effect *WorktreeEffect, rules []orgconstraints.Rule) {
	fp := constraints.NewAttempt(tool, input, cwd, toolUseID).Fingerprint
	queued, start := false, false
	traceDetail := map[string]any{"tool_use_id": toolUseID}
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		if effect != nil && effect.Window != nil && (!effect.Window.Single || effect.independentJudgement) {
			w := effect.Window
			if slices.ContainsFunc(s.PostJudgements, func(j constraints.PostJudgement) bool { return j.ID == w.ID }) {
				return nil
			}
			j := constraints.PostJudgement{ID: w.ID, Tool: tool, GoalRevision: effect.goalRevision, ObserveGoal: s.EffectiveGoal().Status != constraints.GoalComplete && (s.AlignmentPolicy == nil || s.AlignmentPolicy.Mode != "off") && constraints.LoadDriftConfig(scope.Provider).On(), At: time.Now().UTC()}
			for _, m := range effect.Window.nativeMembers {
				if m.Session == scope.Key() {
					constraints.DropStagedPostJudgement(s, m.Key)
				}
			}
			if !effect.capture || effect.Outcome == "unavailable" || len(effect.Changes) == 0 {
				return nil
			}
			if w.Single {
				t := WorktreeTool{Scope: scope, Cwd: cwd, Tool: tool, ID: toolUseID, Input: input, Capture: effect.capture}
				if !finishObservedJudgement(s, &j, scope, t, *effect, rules) {
					return nil
				}
			} else {
				j = groupWindowJudgement(s, scope, *effect, rules)
			}
			if j.Request.Goal == "" && len(j.Request.Items) == 0 {
				return nil
			}
			if constraints.StagePostJudgement(s, j) {
				queued, start = constraints.QueuePostJudgement(s, j.ID, "", time.Now().UTC())
			}
			traceDetail = map[string]any{"window_id": j.ID}
			return nil
		}
		if effect != nil && effect.Outcome == "" && observedShell(tool) {
			constraints.DropStagedPostJudgement(s, nativeToolKey(scope, thread, agent, toolUseID))
			return nil
		}
		if observedShell(tool) {
			id := nativeToolKey(scope, thread, agent, toolUseID)
			if id == "" {
				return nil
			}
			for i := range s.PostJudgements {
				j := &s.PostJudgements[i]
				if j.ID != id || j.Status != constraints.PostJudgeStaged || j.Fingerprint != fp {
					continue
				}
				if effect != nil {
					t := WorktreeTool{Scope: scope, Thread: thread, Agent: agent, Cwd: cwd, Tool: tool, ID: toolUseID, Input: input, Capture: effect.capture}
					if !finishObservedJudgement(s, j, scope, t, *effect, rules) {
						constraints.DropStagedPostJudgement(s, id)
						return nil
					}
				}
				queued, start = constraints.QueuePostJudgement(s, id, "", time.Now().UTC())
				return nil
			}
		} else if toolUseID != "" {
			queued, start = constraints.QueuePostJudgement(s, toolUseID, "", time.Now().UTC())
		} else {
			queued, start = constraints.QueuePostJudgement(s, "", fp, time.Now().UTC())
		}
		return nil
	}); err != nil {
		logger.Printf("goal judge: queue the call's judgement: %v", err)
		return
	}
	if !queued {
		// Nothing was staged for this call (a read, or a call never
		// judged): there is nothing to queue, record or run.
		return
	}
	traceDetail["runner_started"] = start
	trace.Emit(trace.Record{Provider: scope.Provider, SessionID: scope.SessionID, Stage: trace.StageGoalJudgement, Outcome: "queued",
		Detail: traceDetail})
	switch {
	case !start:
	case perCallJudge != nil:
		judge := perCallJudge
		if err := constraints.RunPostJudgements(context.Background(), scope, func(ctx context.Context, s constraints.State, req constraints.BatchRequest) constraints.BatchVerdicts {
			return judge(ctx, &lms.Client{Logger: logger}, s, req)
		}); err != nil {
			logger.Printf("goal judge: %v", err)
		}
	default:
		spawnJudge(logger, scope)
	}
}
