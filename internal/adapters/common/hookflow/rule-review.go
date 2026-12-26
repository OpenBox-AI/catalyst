package hookflow

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

// RuleReview groups equivalent observations for display. Only the original
// receipt references can acknowledge a rule or participate in a binding.
type RuleReview struct {
	Applicability  string   `json:"applicability,omitempty"`
	Verification   string   `json:"verification,omitempty"`
	Source         string   `json:"source,omitempty"`
	ConstraintID   string   `json:"constraint_id,omitempty"`
	AppliesBecause string   `json:"applies_because,omitempty"`
	Title          string   `json:"title"`
	Reason         string   `json:"reason"`
	NextStep       string   `json:"next_step"`
	Count          int      `json:"count"`
	Refs           []string `json:"refs"`
	Outstanding    bool     `json:"outstanding"`
}

var opaqueRuleLabel = regexp.MustCompile("(?i)[0-9a-f]{16,}|[0-9a-f]{8}-[0-9a-f-]{27,}")

func reviewTitle(o constraints.Obligation, redactor *decision.Redactor) string {
	if o.Ref == "tracking-gap" {
		return "Rule history"
	}
	if o.Source == constraints.SourceSession {
		return "Session constraint"
	}
	if o.Prerequisite {
		return "Approval before editing"
	}
	if label := structuralLabel(o.Label); label != "" && !opaqueRuleLabel.MatchString(label) && RedactText(redactor, label) == label {
		return humanLabel(label)
	}
	if o.Mode == "reminder" {
		return "Workflow reminder"
	}
	switch o.Source {
	case constraints.SourcePersonal:
		return "Personal rule"
	case constraints.SourceRepo:
		return "Repository rule"
	}
	return "Rule check"
}

// Use fixed, local suggestions. Never interpolate the instruction into feedback.
func workflowHint(text string) string {
	t := strings.ToLower(text)
	switch {
	case strings.Contains(t, "scout") && strings.Contains(t, "codebase"):
		return "Describe the existing code you checked before making changes."
	case strings.Contains(t, "macos") && strings.Contains(t, "windows"):
		return "Show what you tested on macOS and Windows and flag any gaps."
	case strings.Contains(t, "coding agent providers"):
		return "Show the results for each supported coding agent."
	case strings.Contains(t, "follow") && strings.Contains(t, "design system"):
		return "Compare the changed interface with the design system and show the result."
	}
	return ""
}

var reviewConstraintID = regexp.MustCompile(`^C-[1-9][0-9]{0,9}$`)

func safeInstruction(text string, redactor *decision.Redactor) string {
	if !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool {
		return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
	}) || RedactText(redactor, text) != text {
		return ""
	}
	return strings.TrimSpace(text)
}

func groupReviews(items []constraints.Obligation, labels bool) []RuleReview {
	return projectReviews(items, labels, nil)
}

// Only the local session and decision views supply authored instructions.
// Feedback sent to an agent must never interpolate them.
func projectReviews(items []constraints.Obligation, labels bool, instructions map[string]string) []RuleReview {
	if len(items) == 0 {
		return nil
	}
	redactor := decision.NewRedactor()
	type key struct{ definition, source, uid, mode, title, reason, next, trigger, verification string }
	groups := map[key]int{}
	var reviews []RuleReview
	for _, o := range items {
		if !labels {
			o.Label = ""
			o.Hint = ""
		}
		v := RuleReview{Title: reviewTitle(o, redactor), Outstanding: true, Reason: "Current evidence is missing.", NextStep: "Check the work against this rule and show the result."}
		switch o.Source {
		case constraints.SourceRepo, constraints.SourcePersonal, constraints.SourceSession, constraints.SourceOrg:
			v.Source = o.Source
		}
		v.Applicability, v.Verification = "applies", "pending"
		if title := safeInstruction(instructions[o.Ref], redactor); labels && title != "" {
			v.Title = title
		}
		if o.Source == constraints.SourceSession && reviewConstraintID.MatchString(o.Label) {
			v.ConstraintID = o.Label
		}
		switch o.Trigger {
		case "intent":
			v.AppliesBecause = "The current task requests this work."
		case "ui_intent":
			v.AppliesBecause = "The task requests an interface change."
		case "proposed":
			v.AppliesBecause = "The agent proposed a matching action."
		case "observed":
			v.AppliesBecause = "Catalyst observed a matching action."
		case "command":
			v.AppliesBecause = "A command matched this rule."
		case "completion":
			v.AppliesBecause = "The rule requires a result at completion."
		case "excluded":
			v.AppliesBecause = "The task and recorded actions do not match this rule."
		case "uncertain":
			v.Applicability, v.AppliesBecause = "uncertain", "The available history does not establish whether this rule applies."
		default:
			v.AppliesBecause = "The session recorded this requirement."
		}
		switch {
		case o.Ref == "tracking-gap":
			v.Applicability, v.Verification, v.AppliesBecause = "uncertain", "unverified", "Some rule history is unavailable."
			v.Reason = "The rule history is incomplete."
			v.NextStep = "Restore the session history and retry verification."
		case o.Outcome == constraints.ObligationViolation:
			v.Applicability, v.Verification = "applies", "violated"
			v.AppliesBecause = "A check recorded a violation during this session."
			v.Reason = "The last check found a violation."
			v.NextStep = "Correct the work and run the check again."
			if o.Prerequisite {
				v.Reason = "An edit happened without prior approval."
				v.NextStep = "Ask the developer to review the edit."
			}
		case o.Trigger == "uncertain":
			v.Verification = "unverified"
			v.Reason = "Rule scope needs review."
			v.NextStep = "Check the affected work and retry verification."
		case o.Trigger == "excluded" || o.Outcome == constraints.ObligationNotApplicable:
			v.Applicability = "not_applicable"
			v.Outstanding = false
			v.Reason = "The rule did not apply at the last check."
			v.NextStep = ""
		case o.Outcome == constraints.ObligationSatisfied:
			v.Verification = "verified"
			v.Outstanding = false
			v.Reason = "The last check passed."
			v.NextStep = ""
		case o.Prerequisite:
			v.NextStep = "Show when approval was given or ask the developer to review the edit."
		case o.RequiredFile:
			v.Reason = "Catalyst could not verify the required file."
			v.NextStep = "Check that the file exists in the checkout and retry verification."
		case o.SuiteObserved:
			v.NextStep = "Run the test suite again on the current work."
		case o.Hint != "":
			v.NextStep = o.Hint
		case o.Mode == "reminder":
			v.NextStep = "Complete the requested step and show the result."
		}
		if v.Verification == "pending" && v.Outstanding && (o.RequiredFile || !o.CheckedAt.IsZero()) {
			v.Verification = "unverified"
		}
		if v.Title == "Session constraint" && o.Source == constraints.SourceSession && instructions != nil {
			v.Reason += " The instruction is unavailable for this revision or privacy setting."
		}
		k := key{o.Definition, o.Source, o.RuleUID, o.Mode, v.Title, v.Reason, v.NextStep, o.Trigger, v.Verification}
		i, ok := groups[k]
		if !ok {
			i = len(reviews)
			groups[k] = i
			reviews = append(reviews, v)
		}
		reviews[i].Refs = append(reviews[i].Refs, o.Ref)
		reviews[i].Count++
	}
	return reviews
}

// SessionRuleReviews presents the last recorded outcomes. A disk read cannot
// prove anything about the current checkout. Only a fresh handoff does that.
// Resolve titles locally against the exact rule definition and owner. Never
// substitute a new label for a replaced rule or persist text in the ledger.
func SessionRuleReviews(s constraints.State) []RuleReview {
	return CompletionReadiness(s).Reviews
}

type Readiness struct {
	Reviews   []RuleReview
	Complete  bool
	CheckedAt time.Time
}

// CompletionReadiness reports the most recent saved check. It never measures
// the worktree, resolves a decision or grants an exception.
func CompletionReadiness(s constraints.State) Readiness {
	items := append([]constraints.Obligation(nil), s.FollowThrough.Items...)
	result := Readiness{Complete: s.HistoryGap == "" && !s.Drift.CoverageGap && s.FollowThrough.Pending != "unverified"}
	for _, gap := range constraints.OutstandingObligations(s) {
		if gap.Ref == "tracking-gap" {
			result.Complete = false
			items = append(items, gap)
			break
		}
	}
	for i, o := range items {
		items[i].Label, items[i].Hint = "", ""
		if o.CheckedAt.After(result.CheckedAt) {
			result.CheckedAt = o.CheckedAt.UTC()
		}
	}
	instructions := map[string]string{}
	if s.ProjectRoot == "" || constraints.Canonical(s.ProjectRoot) != s.ProjectRoot {
		result.Complete = false
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), handoffTimeout)
		defer cancel()
		roots, err := handoffRoots(ctx, &s)
		if err != nil {
			result.Complete = false
			roots = []string{s.ProjectRoot}
		}
		capture, err := devconfig.ResolveContentCaptureFor(s.Tool)
		capture = capture && err == nil
		for _, checkout := range roots {
			if ctx.Err() != nil {
				result.Complete = false
				break
			}
			scope := constraints.ScopeOf(s)
			scope.Checkout = checkout
			root, rows, err := CatalystRulesFor(nil, scope, checkout, "", nil)()
			if err != nil || root != "" && root != checkout {
				result.Complete = false
				continue
			}
			in := PerCallInput{Scope: scope, Cwd: checkout, Rules: rows, ruleCheckout: root}
			rules := catalystActiveRules(in, s, perCallFrame{})
			// Pending decisions are bound to the exact inventory measured at proposal.
			if s.FollowThrough.Pending == "" {
				items = reconcileReviewItems(s, in, rules, items)
			}
			resolveReviewTitles(s, in, rules, items, instructions, capture)
		}
	}
	for i, o := range items {
		if _, ok := instructions[o.Ref]; !ok && o.Ref != "tracking-gap" {
			result.Complete = false
			if o.Outcome != constraints.ObligationViolation {
				items[i].Trigger = "uncertain"
			}
		}
		if o.Trigger != "excluded" && (o.Outcome == constraints.ObligationSatisfied || o.Outcome == constraints.ObligationNotApplicable) && !o.HasRecentObservation() {
			items[i].Outcome = constraints.ObligationUnverified
			result.Complete = false
		}
		if o.Trigger == "uncertain" {
			result.Complete = false
		}
	}
	result.Reviews = projectReviews(items, true, instructions)
	return result
}

// Resolve only against the exact rule owner and definition. A judged
// check can contain a compiled criterion instead of the authored text.
func resolveReviewTitles(s constraints.State, in PerCallInput, rules []constraints.ActiveRule, items []constraints.Obligation, instructions map[string]string, capture bool) {
	checkout := in.Scope.Checkout
	for i, o := range items {
		owner := checkout
		if o.Source == constraints.SourcePersonal && o.Owner == constraints.TextHash("") && checkout == s.ProjectRoot {
			owner = ""
		}
		if o.Owner != constraints.TextHash(owner) || o.Ref == "" {
			continue
		}
		for _, r := range rules {
			if o.RuleUID != r.UID || o.Revision != r.RevisionUID || o.Source != r.Source || o.Ref != constraints.ObligationRef(s, r, owner, o.Mode) {
				continue
			}
			text := r.Text
			for _, row := range in.Rules {
				if r.UID == row.RuleUID && ruleSource(row.ScopeType) == r.Source && r.RevisionUID == row.RuleRevisionUID {
					text = row.Instruction
					break
				}
			}
			items[i].Label = r.Label
			if capture || r.Source != constraints.SourceSession {
				items[i].Hint = workflowHint(text)
			}
			items[i].RequiredFile = requiredHandoffFile(text) != ""
			instructions[o.Ref] = ""
			if capture {
				instructions[o.Ref] = text
			}
			break
		}
	}
}

func ReviewSummary(reviews []RuleReview) string {
	var lines []string
	for _, r := range reviews {
		title := r.Title
		if r.ConstraintID != "" {
			title += " (" + r.ConstraintID + ")"
		}
		if r.Count > 1 {
			title += fmt.Sprintf(" (%d checks)", r.Count)
		}
		lines = append(lines, strings.TrimSpace(title+" — "+r.Reason+" "+r.NextStep))
	}
	return strings.Join(lines, "\n")
}

func HandoffGapSummary(s constraints.State) string {
	return ReviewSummary(groupReviews(constraints.OutstandingObligations(s), true))
}
