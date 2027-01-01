package hookflow

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
)

type ruleOpportunity struct {
	rule                           constraints.ActiveRule
	owner, mode, trigger, proposal string
}

// No state write or model call is needed for a repeated opportunity.
func recordRuleOpportunities(ctx context.Context, scope constraints.Scope, before constraints.State, rules []ruleOpportunity, reconcile ...string) error {
	return updateOpportunities(ctx, scope, before, rules, nil, reconcile)
}

func updateOpportunities(ctx context.Context, scope constraints.Scope, before constraints.State, rules []ruleOpportunity, delivered, reconcile []string) error {
	if len(rules) == 0 && len(reconcile) == 0 || scope.SessionID == "" {
		return nil
	}
	seen := make(map[string]constraints.Obligation, len(before.FollowThrough.Items))
	for _, o := range before.FollowThrough.Items {
		seen[o.Ref] = o
	}
	wanted := map[string]bool{}
	changed := false
	for _, r := range rules {
		ref := constraints.ObligationRef(before, r.rule, r.owner, r.mode)
		wanted[ref] = true
		o, ok := seen[ref]
		if !ok || !o.Delivered && slices.Contains(delivered, ref) || o.Trigger == "proposed" && r.trigger == "proposed" && o.Proposal != r.proposal || o.Trigger != r.trigger && (o.Trigger == "" || intentOnly(o) || r.trigger == "command" && o.Trigger == "proposed") {
			changed = true
		}
	}
	remove := func(o constraints.Obligation) bool {
		return intentOnly(o) && o.Source != constraints.SourceSession && slices.Contains(reconcile, o.Owner) && !wanted[o.Ref]
	}
	if !changed && !slices.ContainsFunc(before.FollowThrough.Items, remove) {
		return nil
	}
	_, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		if s.Recovery != nil || !s.SealedAt.IsZero() || !s.Run.StartedAt.Equal(before.Run.StartedAt) || s.Drift.Segment != before.Drift.Segment || s.EffectiveGoal().Revision != before.EffectiveGoal().Revision || s.FollowThrough.Generation != before.FollowThrough.Generation {
			return errors.New("session changed before rule observation")
		}
		f := &s.FollowThrough
		if slices.ContainsFunc(f.Items, remove) {
			f.Items = slices.DeleteFunc(f.Items, remove)
			f.Generation = constraints.NewUID()
			f.Grant = nil
		}
		for _, r := range rules {
			ref := constraints.TrackObligation(s, r.rule, r.owner, r.mode)
			constraints.MarkTrigger(s, ref, r.trigger)
			if slices.Contains(delivered, ref) {
				constraints.DeliverObligation(s, ref)
			}
			if r.trigger == "proposed" {
				for i, o := range f.Items {
					if o.Ref == ref && o.Trigger == "proposed" && o.Proposal != r.proposal {
						f.Items[i].Proposal = r.proposal
						f.Generation = constraints.NewUID()
						f.Grant = nil
					}
				}
			}
		}
		return nil
	})
	return err
}

// A prompt is an opportunity to remind, not evidence of a change. Only
// explicit completion duties and a matching task can start before tool use.
// Never infer a task from rule labels, checkout contents or assistant prose.
var (
	completionDuty = regexp.MustCompile(`(?i)\b(at handoff|before (?:the )?handoff|end (?:each|every) task|every (?:answer|response)|final (?:answer|response))\b`)
	// A request to explain implementation is different from a request to
	// implement. Treat unfamiliar requests conservatively, including when
	// the developer uses another language.
	explanationGoal    = regexp.MustCompile(`(?i)^\s*(?:(?:can|could|would) you )?(?:please )?(?:explain|describe|summarize|what|why|how (?:do|does|is|can)|tell me about|read[- ]only|(?:list|count) (?:(?:all|out|the|of|every) )*(?:files?|folders?|director(?:y|ies)|branches|commits|dependencies|tests))\b`)
	alsoChange         = regexp.MustCompile(`(?i)\b(?:and|then|also) (?:please )?(?:implement|fix|edit|add|update|change|plan|build|delete|remove|create|write|move|rename|merge|refactor)\b`)
	planGoal           = regexp.MustCompile(`(?i)^\s*(?:please )?(?:plan|design|(?:write|prepare|create|draft|propose) (?:an? |the )?(?:implementation )?plan)\b`)
	docsGoal           = regexp.MustCompile(`(?i)^\s*(?:please )?(?:write|update|edit|revise) (?:the )?(?:docs|documentation|readme|guide)\b`)
	diagnosisGoal      = regexp.MustCompile(`(?i)^\s*(?:please )?(?:investigate|debug|diagnose|troubleshoot)\b`)
	featureGoal        = regexp.MustCompile(`(?i)\b(?:new feature|feature request|add support)\b`)
	bugGoal            = regexp.MustCompile(`(?i)\b(?:bug|fix|crash|regression|debug|repair|diagnose|troubleshoot|investigate)\b`)
	planDuty           = regexp.MustCompile(`(?i)\b(?:plan|planning|definition of done)\b`)
	bugDuty            = regexp.MustCompile(`(?i)\b(?:bugs?|debug(?:ging)?|bugfix(?:es)?)\b`)
	featureDuty        = regexp.MustCompile(`(?i)\b(?:new features?|bug fixes|bug fix)\b`)
	implementationDuty = regexp.MustCompile(`(?i)\b(?:implementation|implementing|features? across|coding agent providers?|code changes?|editing|edits?|changes?)\b`)
	uiDuty             = regexp.MustCompile(`(?i)\b(?:ui|ux|user interface|frontend|front-end|design system|shadcn|accessibility|visual design|human interface guidelines)\b`)
	uiPath             = regexp.MustCompile(`(?i)(?:^|/)(?:ui|frontend|components|views|screens)/|\.(?:css|scss|html|tsx|jsx|vue|svelte|storyboard)$`)
	readDuty           = regexp.MustCompile(`(?i)\b(?:read|reads|reading|inspect|inspecting|search|searching|access|accessing|view|viewing|open(?:ing)? (?:a |the )?file)\b`)
)

// A feature-only workflow and a bug-only workflow stay distinct even
// after an edit. Mixed or uncertain tasks keep both checks.
func differentWorkflow(goal, rule string) bool {
	feature, bug := featureGoal.MatchString(goal), bugGoal.MatchString(goal)
	if feature == bug {
		return false
	}
	newFeature := strings.Contains(strings.ToLower(rule), "new feature")
	debug := bugDuty.MatchString(rule)
	return feature && debug && !newFeature || bug && newFeature && !debug
}

func taskDuty(goal constraints.Goal, text string) bool {
	path, _, _ := contentDuty(text)
	if path != "" || requiredHandoffFile(text) != "" || completionDuty.MatchString(text) {
		return true
	}
	// The initial context can arrive before the first user prompt. Revisit
	// conditional rules once we know the goal or observe the relevant action.
	if goal.Text == "" || explanationGoal.MatchString(goal.Text) && !alsoChange.MatchString(goal.Text) {
		return !planDuty.MatchString(text) && !uiDuty.MatchString(text) && !featureDuty.MatchString(text) &&
			!implementationDuty.MatchString(text) && !bugDuty.MatchString(text) && !readDuty.MatchString(text)
	}
	switch {
	case differentWorkflow(goal.Text, text):
		return false
	case planDuty.MatchString(text) && docsGoal.MatchString(goal.Text) && !alsoChange.MatchString(goal.Text):
		return false
	case uiDuty.MatchString(text):
		return uiRequested(goal)
	case planDuty.MatchString(text) && planGoal.MatchString(goal.Text):
		return true
	case (planGoal.MatchString(goal.Text) || diagnosisGoal.MatchString(goal.Text)) &&
		(featureDuty.MatchString(text) || implementationDuty.MatchString(text)) && !alsoChange.MatchString(goal.Text):
		return false
	case featureDuty.MatchString(text):
		return !docsGoal.MatchString(goal.Text) || featureGoal.MatchString(goal.Text) || bugGoal.MatchString(goal.Text)
	case bugDuty.MatchString(text):
		return bugGoal.MatchString(goal.Text) || !docsGoal.MatchString(goal.Text) && !featureGoal.MatchString(goal.Text)
	case implementationDuty.MatchString(text) && !planDuty.MatchString(text):
		return !docsGoal.MatchString(goal.Text) || alsoChange.MatchString(goal.Text)
	case readDuty.MatchString(text):
		return false
	}
	// Unknown prose cannot establish that a duty is irrelevant.
	return true
}

// Action selection, scopes and command prefixes have already been checked.
// Keep specific rules and unknown effects conservative. A broad instruction
// seen during a verified inspection isn't itself a follow-through duty.
func handoffActionApplies(r constraints.ActiveRule, class catalystClass, shape constraints.CallShape, goal constraints.Goal, change, reading bool) bool {
	if class.moment == "first_change" && !change {
		return false
	}
	if class.commandTriggered() || r.Method == constraints.MethodExact || shape.UnknownPath && !reading {
		return true
	}
	if reading {
		return slices.Contains(r.Kinds, constraints.CallRead) && !slices.Contains(r.Kinds, constraints.CallChange) ||
			len(r.Scope) > 0 && !slices.Contains(r.Scope, "**") || readDuty.MatchString(r.Text)
	}
	if change && class.class == ruleclass.Workflow && !completionDuty.MatchString(r.Text) &&
		!explanationGoal.MatchString(goal.Text) && differentWorkflow(goal.Text, r.Text) {
		return false
	}
	if change && len(shape.Paths) > 0 && (uiDuty.MatchString(r.Text) || class.subject == "ui" && class.class == ruleclass.Workflow) {
		return len(r.Scope) > 0 && !slices.Contains(r.Scope, "**") || slices.ContainsFunc(shape.Paths, uiPath.MatchString)
	}
	// An actual code edit overrides an earlier read-only or documentation
	// request. A documentation-only edit doesn't establish feature work.
	if change && docsGoal.MatchString(goal.Text) && len(shape.Paths) > 0 {
		return taskDuty(goal, r.Text) || slices.ContainsFunc(shape.Paths, func(p string) bool { return !strings.HasSuffix(p, ".md") })
	}
	return change || class.class != ruleclass.Workflow
}

func intentOnly(o constraints.Obligation) bool {
	return (o.Trigger == "intent" || o.Trigger == "ui_intent") && o.Outcome == constraints.ObligationUnverified && !o.SuiteObserved
}

var (
	uiSubject     = regexp.MustCompile(`(?i)\b(?:banners?|buttons?|dialogs?|modal|toolbar|navigation bar|sidebar|layout|stylesheet|html|css|slide deck|slides|landing page|web page|dashboard|toast|widget|visual explainer|screen reader)\b`)
	quotedExample = regexp.MustCompile("(`[^`]*`|\"[^\"]*\"|‘[^’]*’|“[^”]*”)")
	withdrawUI    = regexp.MustCompile(`(?i)\b(?:cancel|skip|drop|retract|withdraw|forget|without|exclude|no|do not|don't|don’t|avoid|leave out|never)\b`)
	clauseBreak   = regexp.MustCompile(`(?i)[.;,\n]|\b(?:but|instead|and then)\b`)
	backendOnly   = regexp.MustCompile(`(?i)\b(?:backend|back-end|server|api|database)[ -]only\b`)
)

// scopeSignal is a short-lived fallback for asynchronous or offline goal
// extraction. Never store prompt fragments, paths, or quoted examples.
func scopeSignal(text string) string {
	text = quotedExample.ReplaceAllString(text, "")
	if explanationGoal.MatchString(text) && !alsoChange.MatchString(text) {
		return "explain"
	}
	signal := ""
	for _, c := range clauseBreak.Split(text, -1) {
		if backendOnly.MatchString(c) {
			signal = "backend"
			continue
		}
		if !uiDuty.MatchString(c) && !uiSubject.MatchString(c) {
			continue
		}
		idx := len(c)
		for _, match := range []*regexp.Regexp{uiSubject, uiDuty} {
			if loc := match.FindStringIndex(c); loc != nil {
				idx = min(idx, loc[0])
			}
		}
		if withdrawUI.MatchString(c[:idx]) || docsGoal.MatchString(c) && !strings.Contains(strings.ToLower(c), "html") {
			signal = "backend"
		} else {
			signal = "ui"
		}
	}
	if signal == "" && bugGoal.MatchString(text) {
		return "fix"
	}
	return signal
}

func uiRequested(g constraints.Goal) bool {
	if scopeSignal(g.Text) == "ui" {
		return true
	}
	return slices.ContainsFunc(g.Requirements, func(req string) bool { return scopeSignal(req) == "ui" })
}

func intentTrigger(s constraints.State, text string, subject string) string {
	goal := s.EffectiveGoal()
	signal := ""
	if goal.Revision == s.Run.ScopeRevision {
		signal = s.Run.ReadinessScope
	}
	path, _, _ := contentDuty(text)
	if path != "" || requiredHandoffFile(text) != "" {
		return "completion"
	}
	if uiDuty.MatchString(text) || subject == "ui" {
		if signal == "ui" || signal != "backend" && uiRequested(goal) {
			return "ui_intent"
		}
		return ""
	}
	if completionDuty.MatchString(text) {
		return "completion"
	}
	if taskDuty(goal, text) || goal.Text == "" && (signal == "fix" && bugDuty.MatchString(text) || (signal == "fix" || signal == "ui") && implementationDuty.MatchString(text)) {
		return "intent"
	}
	return ""
}

// Re-evaluate intent on a local copy. An asynchronous goal update or a
// session constraint can arrive between hooks. Never measure or grant here.
func reconcileReviewItems(s constraints.State, in PerCallInput, rules []constraints.ActiveRule, items []constraints.Obligation) []constraints.Obligation {
	classes := newCatalystClasses(in, s)
	owner := in.Scope.Checkout
	for _, r := range rules {
		if r.Probation() || r.Action == "allow" || r.Selector != nil || r.Source == constraints.SourceSession && owner != s.ProjectRoot {
			continue
		}
		class := catalystClass{}
		if r.Method == constraints.MethodJudged {
			class = classes.of(r)
		}
		mode := "enforced"
		if class.class == ruleclass.Workflow {
			mode = "reminder"
		}
		ref := constraints.ObligationRef(s, r, owner, mode)
		if ref == "" {
			continue
		}
		i := slices.IndexFunc(items, func(o constraints.Obligation) bool { return o.Ref == ref })
		if i >= 0 && !intentOnly(items[i]) {
			continue
		}
		trigger := intentTrigger(s, r.Text, class.subject)
		if mode != "reminder" && trigger != "completion" || class.commandTriggered() {
			continue
		}
		if len(r.Scope) > 0 && !slices.Contains(r.Scope, "**") || class.moment == "first_change" || s.Run.StartedAt.IsZero() && s.EffectiveGoal().Text == "" {
			trigger = ""
		}
		if trigger == "" && mode != "reminder" {
			continue
		}
		o := constraints.Obligation{Ref: ref, RuleUID: r.UID, Revision: r.RevisionUID, Owner: constraints.TextHash(owner), Label: r.Label, Source: r.Source, Mode: mode, Trigger: trigger, Outcome: constraints.ObligationUnverified}
		if i >= 0 {
			o = items[i]
			o.Trigger = trigger
		}
		if trigger == "" {
			o.Trigger = "excluded"
			o.Outcome = constraints.ObligationNotApplicable
		}
		if i >= 0 {
			items[i] = o
		} else {
			items = append(items, o)
		}
	}
	return items
}
