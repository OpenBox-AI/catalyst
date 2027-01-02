package hookflow

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const worktreeEffectStage = "goal.worktree_effect"

// worktreeSummary carries a bounded, redacted representation of measured
// changes for the agent and the configured local judgement pipeline.
func worktreeSummary(root string, e WorktreeEffect) string {
	var b strings.Builder
	fmt.Fprintln(&b, "OpenBox observed worktree changes")
	fmt.Fprintf(&b, "Evidence: %s", e.Outcome)
	if e.Reason != "" {
		fmt.Fprintf(&b, " (%s)", e.Reason)
	}
	if e.failed {
		fmt.Fprint(&b, ", tool reported failure")
	}
	fmt.Fprintln(&b, ". The comparison covers Git-visible paths during the hook window. Other processes can write during it.")
	for _, ch := range e.Changes {
		p := redact(constraints.ShownPath(ch.Path, root))
		if ch.OldPath != "" {
			p = redact(constraints.ShownPath(ch.OldPath, root)) + " -> " + p
		}
		fmt.Fprintf(&b, "%s %q", ch.Op, p)
		if ch.Reason != "" {
			fmt.Fprintf(&b, " (%s)", ch.Reason)
		}
		b.WriteByte('\n')
		if e.capture {
			for _, line := range ch.Removed {
				fmt.Fprintf(&b, "- %s\n", line)
			}
			for _, line := range ch.Added {
				fmt.Fprintf(&b, "+ %s\n", line)
			}
		}
		if b.Len() > 3800 {
			break
		}
	}
	if b.Len() > 3800 {
		return TruncateBytes(b.String(), 3800) + "\n[Display truncated.]"
	}
	return strings.TrimSpace(b.String())
}

func (w *WindowEffect) describeGroup() string {
	if w == nil || w.Single {
		return ""
	}
	return "These changes occurred while these tool calls were running: " + strings.Join(slices.Concat(w.Members, w.OtherRunning), ", ") + ". The writer is uncertain."
}
func (w *WindowEffect) membersForPath(path string) []string {
	if id := w.DeclaredBy[path]; id != "" {
		return []string{id}
	}
	return slices.Concat(w.Members, w.OtherRunning)
}
func (e WorktreeEffect) flag(s *constraints.State, t WorktreeTool, path, kind, uid, reason string) {
	if path == "" {
		return
	}
	ids := []string{t.ID}
	if e.Window != nil {
		abs := path
		if !filepath.IsAbs(path) {
			abs = filepath.Join(s.ProjectRoot, path)
		}
		ids = e.Window.membersForPath(abs)
	}
	f := constraints.FlaggedChange{Path: redact(constraints.ShownPath(path, s.ProjectRoot)), Kind: kind, Rule: uid, Reason: redact(reason), ToolUseIDs: ids, At: time.Now().UTC()}
	if len(ids) == 1 {
		f.ToolUseID = ids[0]
	}
	constraints.FlagChange(s, f)
}
func (e WorktreeEffect) evidenceRoot(fallback string) string {
	if e.Window != nil && e.Window.Checkout != "" {
		return e.Window.Checkout
	}
	return fallback
}

func (e WorktreeEffect) revisionFor(scope constraints.Scope) int {
	if e.Window == nil || len(e.Window.nativeMembers) == 0 {
		return e.goalRevision
	}
	key := scope.Key()
	for _, m := range e.Window.nativeMembers {
		if m.Session == key && m.GoalRevision != nil {
			return *m.GoalRevision
		}
	}
	if e.Window.nativeMembers[0].Session != key {
		return -1
	}
	return e.goalRevision
}

func (e *WorktreeEffect) record(logger *log.Logger, scope constraints.Scope, activity TraceActivity, t WorktreeTool, rules []orgconstraints.Rule) {
	if e.Outcome == "" {
		return
	}
	e.goalRevision = e.revisionFor(scope)
	var considered []Considered
	for _, set := range e.sets {
		if set.err != nil {
			if !slices.Contains(e.Window.Gaps, "rules_unavailable") {
				e.Window.Gaps = append(e.Window.Gaps, "rules_unavailable")
			}
			e.Gaps = append(e.Gaps, AgentNotice{Kind: NoticeGap, Source: "rule", Ref: set.name, ReasonCode: "rules_unavailable"})
		}
	}
	var drift []string
	var messages, findings, open []string
	stateGap := false
	area := "unavailable"
	group := e.Window != nil && !e.Window.Single
	if e.attributableWindow() || group && e.Outcome != "unavailable" {
		repaired := e.keptSince(scope, rules)
		_, err := constraints.Update(scope, func(s *constraints.State) error {
			if s.EffectiveGoal().Revision != e.goalRevision {
				stateGap = true
				messages = append(messages, "Goal and rule evaluation unavailable because the session goal changed during the observation window.")
				considered = append(considered, Considered{RuleUID: constraints.GoalItemID, Result: "stale"})
				return nil
			}
			e.evaluated = true
			reconcileProposals(s, t, *e, rules)
			recordSuiteObservation(s, t, *e, rules)
			observeReminderFiles(s, *e, rules)
			if !e.pathGap {
				s.Run.Flagged = slices.DeleteFunc(s.Run.Flagged, func(f constraints.FlaggedChange) bool {
					return (f.ToolUseID == t.ID || group && slices.Contains(e.Window.Members, f.ToolUseID)) && f.Kind == constraints.SignalUnavailable && f.Path == ""
				})
			}
			e.owed = slices.Clone(s.LateChecks)
			constraints.SettleRuleChecks(s, repaired)
			if len(e.Changes) == 0 {
				open = e.settleLate(s, t, rules, nil)
				if e.Outcome == "no_change" {
					area = "no_visible_changes"
				}
				return nil
			}
			cfg := constraints.LoadDriftConfig(scope.Provider)
			d := constraints.EvaluateDrift(*s, observedDriftChanges(e.Changes), cfg)
			switch {
			case d.Unavailable || len(d.Defer) > 0:
			case !d.Active || len(s.EffectiveGoal().AreaPaths) == 0:
				area = "not_applicable"
			case e.Outcome == "verified" || !e.pathGap:
				area = "within_area"
			}
			for _, sig := range d.Signals {
				if sig.Kind == constraints.SignalOutsideArea {
					area = "outside_area"
					if group {
						e.flag(s, t, sig.Path, sig.Kind, "", "outside the goal area")
					}
					findings = append(findings, "Goal area observation: outside area.")
				}
				drift = append(drift, sig.Kind)
			}
			if s.Run.ReviewSent && !s.Run.ReviewDone {
				constraints.RecordReviewChanges(s, e.Changes)
			}
			a := constraints.NewAttempt(t.Tool, t.Input, t.Cwd, t.ID)
			if group {
				a = constraints.Attempt{ID: e.Window.ID}
			}
			decision := constraints.Decide(*s, e.Changes, a)
			checked := make(map[string]bool)
			for _, f := range decision.Findings {
				if f.Result == constraints.ResultViolation {
					e.flag(s, t, f.Path, constraints.FlagObservedViolation, f.ConstraintUID, "breaks constraint "+f.DisplayID)
				}
			}
			evaluated := slices.Concat(decision.Findings, decision.Passed, decision.Notifications)
			for _, f := range evaluated {
				checked[f.ConstraintUID] = true
				result := f.Result
				if strings.HasPrefix(f.Reason, "latched:") {
					result = "excepted"
				}
				considered = append(considered, Considered{RuleSet: "session", RuleUID: f.ConstraintUID, Label: f.DisplayID, Method: f.Kind, Result: result})
				line := fmt.Sprintf("Constraint %s (%s): %s", f.DisplayID, f.Kind, result)
				messages = append(messages, line)
				if result == constraints.ResultViolation {
					findings = append(findings, line)
				}
			}
			for _, c := range s.AllConstraints() {
				if checked[c.UID] || c.Released || c.Check == nil || !c.Check.Enforcing() {
					continue
				}
				result := celcheck.OutcomeOK
				if e.pathGap || len(decision.Findings) > 0 {
					result = "unavailable"
				}
				considered = append(considered, Considered{RuleSet: "session", RuleUID: c.UID, Label: c.ID, Method: c.Check.Kind, Result: result})
				messages = append(messages, fmt.Sprintf("Constraint %s (%s): %s", c.ID, c.Check.Kind, result))
			}
			late := map[string]lateOutcome{}
			for _, item := range e.windowChecks(scope, *s, t, rules) {
				r := item.rule
				late[r.UID] = lateOutcome{outcome: "not_checked"}
				if item.operationGap {
					e.Gaps = append(e.Gaps, AgentNotice{Kind: NoticeGap, Source: "rule", Ref: structuralLabel(r.Label), ReasonCode: "operation_unverified"})
					considered = append(considered, Considered{RuleSet: item.set, RuleUID: r.UID, Label: r.Label, Method: r.Method, Result: "not_checked", Reason: "operation_unverified"})
					continue
				}
				if item.triggerGap {
					if !slices.Contains(e.Window.Gaps, "group_window") {
						e.Window.Gaps = append(e.Window.Gaps, "group_window")
					}
					considered = append(considered, Considered{RuleSet: item.set, RuleUID: r.UID, Label: r.Label, Method: r.Method, Result: "not_checked", Reason: "group_window"})
					continue
				}
				if r.Method == constraints.MethodUncompiled {
					considered = append(considered, Considered{RuleSet: item.set, RuleUID: r.UID, Label: r.Label, Method: r.Method, Result: "not_checked"})
					continue
				}
				observeFileDuty(s, item, *e)

				if r.Method == constraints.MethodJudged {
					result := "judged_after"
					if !e.capture {
						result = "not_checked"
					}
					considered = append(considered, Considered{RuleSet: item.set, RuleUID: r.UID, Label: r.Label, Method: r.Method, Result: result})
					continue
				}
				outcome, violations, uncertain := item.evaluate(*e)
				var paths []constraints.LatePath
				putBack := false
				if outcome == outcomeBreaks {
					evidence := e.evidenceRoot(scope.Checkout)
					paths, putBack = e.latePaths(evidence, t.ID, r, violations)
					if putBack = putBack || onlyBrokenPaths(repaired, evidence, r, violations); putBack {
						outcome, violations = celcheck.OutcomeOK, nil
					}
				}
				late[r.UID] = lateOutcome{outcome, paths, putBack}
				if outcome == "unavailable" && observedExact(item.call, r).Err == nil {
					// The text that is missing is not text the rule asks for.
					late[r.UID] = lateOutcome{outcome: celcheck.OutcomeOK}
				}
				// A refused attempt is not a violation in the checkout. Record
				// contradictory evidence only after the receiver sees the change.
				if outcome == outcomeBreaks && !uncertain && !e.pathGap && e.attributableWindow() && !r.Probation() && r.Action != "allow" {
					ref := constraints.TrackObligation(s, r, item.root, "enforced", item.authored)
					work := constraints.TextHash(t.key() + "\x00" + t.fingerprint() + "\x00" + r.RevisionUID)
					constraints.ReviseObligationWork(s, ref, work)
					constraints.ObserveObligation(s, ref, work, constraints.ObligationViolation)
				}
				reason := ""
				if uncertain {
					reason = "group_window"
					if !slices.Contains(e.Window.Gaps, reason) {
						e.Window.Gaps = append(e.Window.Gaps, reason)
					}
				}
				if outcome == outcomeBreaks && r.Action != "allow" {
					for _, change := range violations {
						e.flag(s, t, change.Path, constraints.FlagObservedViolation, r.UID, "breaks rule "+r.Label)
					}
				}
				considered = append(considered, Considered{RuleSet: item.set, RuleUID: r.UID, Label: r.Label, Method: r.Method, Result: outcome, Reason: reason})
				line := "Rule " + r.Label + ": " + outcome
				if len(e.sets) > 1 {
					line += " (" + item.set + " repository " + filepath.Base(item.root) + ")"
				}
				messages = append(messages, line)
				if outcome == outcomeBreaks && r.Action != "allow" {
					findings = append(findings, line)
				}
			}
			open = e.settleLate(s, t, rules, late)
			return nil
		})
		if err != nil {
			e.evaluated = false
			logger.Printf("local constraints: record observed changes: %v", err)
			stateGap = true
			messages = append(messages, "Goal and rule evaluation unavailable.")
		}
	}
	if !e.evaluated {
		// Nothing above read the checks this action owes, or kept what it read.
		if s, err := constraints.Load(scope); err == nil {
			open = e.settleLate(&s, t, rules, nil)
		}
	}
	// First, as the rest can be cut.
	findings, messages = append(slices.Clone(open), findings...), append(open, messages...)
	root := e.evidenceRoot(scope.Checkout)
	summary := worktreeSummary(root, *e)
	detail := map[string]any{"evaluated": e.evaluated, "changed_files": len(e.Changes), "reason": e.Reason, "drift": drift, "considered": considered,
		"goal_area": area, "scope": "native_hook_window", "tool_use_id": t.ID, "paths": observedPaths(root, e.Changes)}
	if e.failed {
		detail["completion"] = "failed"
	}
	if e.capture && len(e.Changes) > 0 {
		detail["diff"] = trace.BodyWithCapture(summary, true)
	}
	addWindowFields(detail, e.Window)
	emitWorktreeEffect(activity, *e, detail)
	gap := AgentNotice{Kind: NoticeGap, Source: "observation", Ref: "worktree-observation", ReasonCode: "observation_unmeasured"}
	if e.Outcome == "unavailable" || e.Outcome == "partial" || e.pathGap || stateGap {
		e.Gaps = append(e.Gaps, gap)
	}
	for _, row := range considered {
		if row.Reason == "group_window" {
			e.Gaps = append(e.Gaps, AgentNotice{Kind: NoticeGap, Source: "rule", Ref: row.RuleSet, ReasonCode: "group_window"})
			continue
		}
		switch row.Result {
		case "unavailable", "not_checked":
			e.Gaps = append(e.Gaps, AgentNotice{Kind: NoticeGap, Source: "rule", Ref: "rule-check-unavailable", ReasonCode: "rules_not_checked"})
		}
	}
	if group {
		if len(findings) > 0 {
			findings = append([]string{e.Window.describeGroup()}, findings...)
		}
		summary = JoinNotes(summary, e.Window.describeGroup())
	}
	if devconfig.Standalone() {
		if len(findings) > 0 {
			e.Findings = append(e.Findings, findingNotice("observation", "worktree-observation", t.Tool,
				TruncateBytes(redact(strings.Join(findings, "\n")), 1200), "Inspect the reported worktree changes and verify they match the authorized task."))
		}
	} else if len(open) > 0 || e.Outcome != "no_change" && e.Reason != "worktree_unavailable" && e.Reason != "no_checkout" && e.Reason != "missing_baseline" && e.Reason != "missing_native_identity" {
		// The organization hook already delivers the complete observation in
		// its native context. Keep those bytes, including all coverage detail.
		messages = append(messages, "Goal area observation: "+strings.ReplaceAll(area, "_", " ")+".")
		e.Findings = append(e.Findings, AgentNotice{Kind: NoticeNote, Reason: JoinNotes(summary, TruncateBytes(redact(strings.Join(messages, "\n")), 1200))})
	}
	activity.DeliverAgentNotices(e.Gaps...)
}

type observedPath struct {
	Path     string `json:"path"`
	OldPath  string `json:"old_path,omitempty"`
	Op       string `json:"op"`
	Coverage string `json:"coverage"`
}

func observedPaths(root string, changes []constraints.FileChange) []observedPath {
	paths := make([]observedPath, 0, min(len(changes), maxObservedChanges))
	for _, ch := range changes[:min(len(changes), maxObservedChanges)] {
		p := observedPath{Path: redact(constraints.ShownPath(ch.Path, root)), Op: ch.Op, Coverage: ch.Coverage}
		if ch.OldPath != "" {
			p.OldPath = redact(constraints.ShownPath(ch.OldPath, root))
		}
		paths = append(paths, p)
	}
	return paths
}

func observedDriftChanges(changes []constraints.FileChange) []constraints.FileChange {
	out := slices.Clone(changes)
	for _, ch := range changes {
		if ch.OldPath != "" {
			out = append(out, constraints.FileChange{Path: ch.OldPath, CanonicalPath: ch.OldCanonicalPath,
				Op: constraints.OpDelete, Coverage: constraints.CoveragePathOnly})
		}
	}
	return out
}

func observedExact(call celcheck.Call, r constraints.ActiveRule) celcheck.Result {
	checker, err := celcheck.Compile(r.Expr)
	if err != nil {
		return celcheck.Result{Err: err}
	}
	return checker.Eval(call)
}

func observedRuleFrame(scope constraints.Scope, s constraints.State, t WorktreeTool, changes []constraints.FileChange, rules []orgconstraints.Rule) perCallFrame {
	history, running := sessionCalls(s, scope.Checkout, t.ID)
	call := celcheck.Call{Input: checkinput.Build(checkinput.Params{Tool: t.Tool, ToolInput: t.Input,
		RepoRoot: scope.Checkout, Changes: changes, Session: checkinput.Session{Goal: s.EffectiveGoal().Text, History: history}}),
		Root: scope.Checkout, Changes: changes, Running: running}
	// A shell command remains a native shell tool, but these are its actual
	// file effects. Give path/content checks their change-shaped input.
	call.Input.Action.Kind = checkinput.KindChange
	call.Input.Action.Command, _ = shellcmd.FromToolInput(t.Input)
	call.Input.Action.Command = TruncateBytes(call.Input.Action.Command, checkinput.MaxCommandBytes)
	if len(call.Input.Action.Changes) > 0 {
		call.Input.Action.Target = call.Input.Action.Changes[0].Path
	}
	shape := callShape(call)
	shape.MCP = t.MCP
	if shape.MCP == nil && t.Tool != "worktree window" {
		shape.MCP = NativeMCPInvocation(scope.Provider, t.Tool, t.Cwd, scope.Checkout)
	}
	for _, c := range call.Input.Action.Changes {
		if c.OldPath != "" && checkinput.IsInRepo(c.OldPath) {
			shape.Paths = append(shape.Paths, c.OldPath)
		}
	}
	apply, uncompiled := constraints.Applicable(activeRules(rules, s), shape)
	return perCallFrame{call: call, shape: shape, kind: checkinput.KindChange, apply: apply, uncompiled: uncompiled}
}

// groupWindowJudgement carries measured evidence and structural member actions.
func groupWindowJudgement(s *constraints.State, scope constraints.Scope, e WorktreeEffect, rules []orgconstraints.Rule) constraints.PostJudgement {
	w := e.Window
	j := constraints.PostJudgement{ID: w.ID, Tool: "worktree window", WindowMembers: slices.Concat(w.Members, w.OtherRunning), WindowUncertain: true, Inferred: true, GoalRevision: e.goalRevision, At: time.Now().UTC()}
	j.Request.Changing = len(e.Changes) > 0
	j.Request.Action = worktreeSummary(e.evidenceRoot(scope.Checkout), e) + "\n" + w.describeGroup()
	for _, m := range w.nativeMembers {
		j.Request.Action += "\n" + m.ID + " (" + m.ToolKind + ")"
	}
	if j.Request.Changing {
		j.Trigger = redact(constraints.ShownPath(e.Changes[0].Path, e.evidenceRoot(scope.Checkout)))
	}
	if s.EffectiveGoal().Revision != e.goalRevision {
		return j
	}
	if s.EffectiveGoal().Status != constraints.GoalComplete && (s.AlignmentPolicy == nil || s.AlignmentPolicy.Mode != "off") && constraints.LoadDriftConfig(scope.Provider).On() {
		j.Request.Goal = s.EffectiveGoal().Text
	}
	for _, item := range e.windowChecks(scope, *s, WorktreeTool{}, rules) {
		r := item.rule
		if item.operationGap || item.triggerGap || r.Method != constraints.MethodJudged {
			continue
		}
		j.Rules = append(j.Rules, item.judgedItem())
		j.Request.Items = append(j.Request.Items, constraints.BatchItem{ID: r.UID, Criterion: r.Text})
	}
	return j
}

func finishObservedJudgement(s *constraints.State, j *constraints.PostJudgement, scope constraints.Scope, t WorktreeTool, e WorktreeEffect, rules []orgconstraints.Rule) bool {
	intent := j.Request.Action
	j.Request.Action = worktreeSummary(scope.Checkout, e)
	if !e.attributableWindow() || len(e.Changes) == 0 {
		// Command intent can still matter (a publish or push, for
		// example), but an absent observation cannot prove a clean run.
		j.WindowUncertain = true
		if e.Outcome != "no_change" {
			j.Inferred = true
		}
		if intent != "" {
			j.Request.Action += "\nRequested action: " + TruncateBytes(intent, 1500)
		}
	} else {
		j.Request.Changing = true
		j.WindowUncertain = e.pathGap
		if j.WindowUncertain {
			j.Inferred = true
		}
		j.Trigger = redact(constraints.ShownPath(e.Changes[0].Path, scope.Checkout))
		if t.Capture && intent != "" {
			j.Request.Action += "\nRequested action: " + TruncateBytes(intent, 1500)
		}
		if j.GoalRevision == s.EffectiveGoal().Revision {
			if j.Request.Goal == "" && j.ObserveGoal {
				j.Request.Goal = s.EffectiveGoal().Text
			}
			if j.Request.Goal != "" {
				observations := structuralGoalEvidence(scope.Provider, *s, observedDriftChanges(e.Changes))
				j.Request.Action = goalActionEvidence(j.Request.Action, observations)
			}
			for _, item := range e.windowChecks(scope, *s, t, rules) {
				r := item.rule
				if item.operationGap || item.triggerGap || r.Method != constraints.MethodJudged {
					continue
				}
				bindJudgementEvidence(s, item, e, j.ID)
				if idx := slices.IndexFunc(j.Rules, func(prev constraints.JudgedItem) bool { return prev.UID == r.UID }); idx >= 0 {
					j.Rules[idx] = item.judgedItem()
					for k := range j.Request.Items {
						if j.Request.Items[k].ID == r.UID {
							j.Request.Items[k].Criterion = r.Text
						}
					}

					continue
				}
				j.Rules = append(j.Rules, item.judgedItem())
				j.Request.Items = append(j.Request.Items, constraints.BatchItem{ID: r.UID, Criterion: r.Text})
			}
		}
	}
	// Two invocations of the same shell text can have different effects.
	// A command-fingerprint cache hit would reuse a judgement on other files.
	j.Request.Fingerprint = ""
	return j.Request.Goal != "" && j.Request.Changing || len(j.Request.Items) > 0
}

// MarkMissingWorktreeResults records remaining windows before a session's
// Stop review. A new snapshot cannot prove which of the writes in the window
// came from an invocation whose host completion never arrived.
func MarkMissingWorktreeResults(ctx context.Context, activity TraceActivity, scope constraints.Scope, capture bool) {
	closeSessionWindows(ctx, activity, scope, windowEvent{Kind: "turn_end"}, capture)
}

// MarkMissingTurnWorktreeResults settles only the named native turn and agent.
// Older untagged members still match a Stop from a host without turn IDs.
func MarkMissingTurnWorktreeResults(ctx context.Context, activity TraceActivity, scope constraints.Scope, agent, turn string, capture bool) {
	closeSessionWindows(ctx, activity, scope, windowEvent{Kind: "native_turn_end", Agent: agent, Turn: correlationID(turn)}, capture)
}

// MarkMissingSubagentWorktreeResults settles only members owned by the
// stopped subagent. A missing child identifier cannot close its parent's work.
func MarkMissingSubagentWorktreeResults(ctx context.Context, activity TraceActivity, scope constraints.Scope, agent, turn string, capture bool) {
	if agent != "" {
		closeSessionWindows(ctx, activity, scope, windowEvent{Kind: "agent_end", Agent: agent, Turn: correlationID(turn)}, capture)
	}
}

func closeSessionWindows(ctx context.Context, activity TraceActivity, scope constraints.Scope, end windowEvent, capture bool) {
	if !localConstraintsOn() || scope.SessionID == "" {
		return
	}
	dir, err := worktreeObservationDir()
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	ctx, done := context.WithTimeout(ctx, observationDeadline)
	defer done()
	end.Session = scope.Key()
	for _, entry := range entries {
		key, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !worktreeRegistryKey.MatchString(key) {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		var e WorktreeEffect
		err := editWorktreeRegistry(ctx, key, func(reg *worktreeRegistry, now time.Time) bool {
			previous := len(reg.Carry) + len(reg.Background)
			reg.Carry = slices.DeleteFunc(reg.Carry, end.endsMember)
			reg.Background = slices.DeleteFunc(reg.Background, end.endsMember)
			changed := previous != len(reg.Carry)+len(reg.Background)
			w := reg.Active
			if w == nil {
				return changed
			}
			if !slices.ContainsFunc(w.Members, func(m windowMember) bool { return end.endsMember(m) && !m.Done }) {
				return changed
			}
			if w.apply(end) {
				e = reg.close(ctx, capture)
			}
			return true
		})
		if err != nil {
			activity.Emit(trace.Record{Stage: worktreeEffectStage, Outcome: "unavailable", Detail: map[string]any{"reason": "observation_state"}})
			continue
		}
		if e.Window != nil {
			settleClosedWindow(activity, scope, e)
		}
	}
}

func addWindowFields(detail map[string]any, w *WindowEffect) {
	if w != nil {
		detail["window_id"] = w.ID
		detail["members"] = w.Members
		if len(w.OtherRunning) > 0 {
			detail["other_running_members"] = w.OtherRunning
		}
		detail["single"] = w.Single
		if !w.Single {
			delete(detail, "tool_use_id")
		}
		detail["gaps"] = w.Gaps
	}
}

// A rotation or expiry can be observed by an unrelated hook. Resolve a
// participating scope by verifying its existing session envelope and key.
func (w *WindowEffect) participatingScope(current constraints.Scope) (constraints.Scope, bool) {
	if slices.ContainsFunc(w.nativeMembers, func(m windowMember) bool { return m.Session == current.Key() }) {
		return current, true
	}
	for _, m := range w.nativeMembers {
		if !worktreeRegistryKey.MatchString(m.Session) {
			continue
		}
		st, err := sessionstate.StoreFor(m.Provider)
		if err != nil {
			continue
		}
		name := m.Session + ".json"
		raw, err := devconfig.ReadRegular(filepath.Join(st.Dir, name), sessionstate.MaxFileBytes)
		if err != nil {
			continue
		}
		if entry, ok := sessionstate.DecodeEntry(name, raw); ok && entry.Scope.Provider == m.Provider {
			return entry.Scope, true
		}
	}
	return constraints.Scope{}, false
}

func settleClosedWindow(activity TraceActivity, current constraints.Scope, e WorktreeEffect) {
	emitWorktreeMembers(activity, e)
	scope, ok := e.Window.participatingScope(current)
	if !ok || e.Window.Single && !e.attributableWindow() {
		emitClosedWindow(activity, e)
		return
	}
	if scope != current {
		activity = TraceActivity{InvocationID: activity.InvocationID, Provider: scope.Provider, Kind: "observation"}.WithScope(scope)
	}
	gate := OrgGate{Scope: scope, Cwd: scope.Checkout}
	e.sets = loadWindowRuleSets(scope.Checkout, e.Window.Checkout, nil, gate.catalystRulesAt)
	t := WorktreeTool{Scope: scope, Tool: "worktree window", Capture: e.capture}
	e.record(log.Default(), scope, activity, t, nil)
	note, _ := DeliverNotices(devconfig.Standalone(), "", "", e.Findings)
	if note != "" {
		queueWarnings(log.Default(), scope.Provider, scope.SessionID, note)
	}
	if !e.Window.Single && e.evaluated && len(e.Changes) > 0 {
		queueToolJudgement(log.Default(), scope, scope.Checkout, t.Tool, nil, "", "", "", &e, nil)
	}
}

func emitClosedWindow(activity TraceActivity, e WorktreeEffect) {
	if e.Window == nil {
		return
	}
	detail := map[string]any{"evaluated": false, "considered": []Considered{}, "reason": e.Reason, "changed_files": len(e.Changes), "scope": "native_hook_window", "paths": observedPaths(e.Window.Checkout, e.Changes), "goal_area": "unavailable"}
	addWindowFields(detail, e.Window)
	if e.capture && len(e.Changes) > 0 {
		detail["diff"] = trace.BodyWithCapture(worktreeSummary(e.Window.Checkout, e), true)
	}
	emitWorktreeEffect(activity, e, detail)
}

func emitWorktreeEffect(activity TraceActivity, e WorktreeEffect, detail map[string]any) {
	if activity.InvocationID == "" {
		return
	}
	r := trace.Record{Stage: worktreeEffectStage, Outcome: e.Outcome, Detail: detail}
	trace.Emit(windowEffectRecord(activity, e.Window, r))
}

func windowEffectRecord(activity TraceActivity, w *WindowEffect, effect trace.Record) trace.Record {
	if w != nil && !w.Single {
		activity.Correlation.ToolCallID = ""
		activity.Tool = ""
	}
	return activity.Record(effect)
}

func emitWorktreeMembers(activity TraceActivity, e WorktreeEffect) {
	if activity.InvocationID == "" || e.Window == nil {
		return
	}
	for _, member := range windowMemberRecords(activity, *e.Window, e.Outcome) {
		trace.Emit(member)
	}
}

func windowMemberRecords(activity TraceActivity, w WindowEffect, outcome string) []trace.Record {
	var out []trace.Record
	for i, id := range w.Members {
		r := trace.Record{Stage: "goal.worktree_member", Outcome: outcome, Detail: map[string]any{"window_id": w.ID, "tool_use_id": id}, Correlation: &trace.Correlation{ToolCallID: correlationID(id)}}
		if i < len(w.nativeMembers) {
			m := w.nativeMembers[i]
			r.Provider = m.Provider
			r.HookInvocationID = m.Invocation
			if m.Session != "" {
				r.SessionRef = "sref1_" + m.Session
			}
			if r.SessionRef == activity.SessionRef {
				r.SessionID = activity.SessionID
			}
			r.Activity = &trace.ActivityEvidence{Version: 1, Source: "hook", Kind: "tool", Tool: structuralLabel(m.ToolKind)}
		}
		out = append(out, r)
	}
	return out
}
