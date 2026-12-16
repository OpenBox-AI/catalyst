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
	rule        constraints.ActiveRule
	owner, mode string
}

// No state write or model call is needed for a repeated opportunity.
func recordRuleOpportunities(ctx context.Context, scope constraints.Scope, before constraints.State, rules []ruleOpportunity) error {
	if len(rules) == 0 || scope.SessionID == "" {
		return nil
	}
	seen := make(map[string]bool, len(before.FollowThrough.Items))
	for _, o := range before.FollowThrough.Items {
		seen[o.Ref] = true
	}
	all := true
	for _, r := range rules {
		if !seen[constraints.ObligationRef(before, r.rule, r.owner, r.mode)] {
			all = false
			break
		}
	}
	if all {
		return nil
	}
	_, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		if s.Recovery != nil || !s.SealedAt.IsZero() || !s.Run.StartedAt.Equal(before.Run.StartedAt) || s.Drift.Segment != before.Drift.Segment {
			return errors.New("session changed before rule observation")
		}
		for _, r := range rules {
			constraints.TrackObligation(s, r.rule, r.owner, r.mode)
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
	explanationGoal    = regexp.MustCompile(`(?i)^\s*(?:(?:can|could|would) you )?(?:please )?(?:explain|describe|summarize|what|why|how (?:do|does|is|can)|tell me about|read[- ]only)\b`)
	alsoChange         = regexp.MustCompile(`(?i)\b(?:and|then|also) (?:please )?(?:implement|fix|edit|add|update|change|plan|build)\b`)
	planGoal           = regexp.MustCompile(`(?i)^\s*(?:please )?(?:plan|design|(?:write|prepare|create|draft|propose) (?:an? |the )?(?:implementation )?plan)\b`)
	docsGoal           = regexp.MustCompile(`(?i)^\s*(?:please )?(?:write|update|edit|revise) (?:the )?(?:docs|documentation|readme|guide)\b`)
	diagnosisGoal      = regexp.MustCompile(`(?i)^\s*(?:please )?(?:investigate|debug|diagnose|troubleshoot)\b`)
	featureGoal        = regexp.MustCompile(`(?i)\b(?:new feature|feature request|add support)\b`)
	bugGoal            = regexp.MustCompile(`(?i)\b(?:bug|fix|crash|regression|debug|repair|diagnose|troubleshoot|investigate)\b`)
	planDuty           = regexp.MustCompile(`(?i)\b(?:plan|planning|definition of done)\b`)
	bugDuty            = regexp.MustCompile(`(?i)\b(?:bugs?|debug(?:ging)?|bugfix(?:es)?)\b`)
	featureDuty        = regexp.MustCompile(`(?i)\b(?:new features?|bug fixes|bug fix)\b`)
	implementationDuty = regexp.MustCompile(`(?i)\b(?:implementation|implementing|features? across|coding agent providers?|code changes?|editing|edits?|changes?)\b`)
	uiDuty             = regexp.MustCompile(`(?i)\b(?:ui|user interface|frontend|front-end|design system)\b`)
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
		return uiDuty.MatchString(goal.Text)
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
	if change && len(shape.Paths) > 0 && uiDuty.MatchString(r.Text) {
		return uiDuty.MatchString(goal.Text) && !explanationGoal.MatchString(goal.Text) || slices.ContainsFunc(shape.Paths, uiPath.MatchString)
	}
	// An actual code edit overrides an earlier read-only or documentation
	// request. A documentation-only edit doesn't establish feature work.
	if change && docsGoal.MatchString(goal.Text) && len(shape.Paths) > 0 {
		return taskDuty(goal, r.Text) || slices.ContainsFunc(shape.Paths, func(p string) bool { return !strings.HasSuffix(p, ".md") })
	}
	return change || class.class != ruleclass.Workflow
}
