package hookflow

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

// RuleReview groups equivalent observations for display. Only the original
// receipt references can acknowledge a rule or participate in a binding.
type RuleReview struct {
	Title       string   `json:"title"`
	Reason      string   `json:"reason"`
	NextStep    string   `json:"next_step"`
	Count       int      `json:"count"`
	Refs        []string `json:"refs"`
	Outstanding bool     `json:"outstanding"`
}

var opaqueRuleLabel = regexp.MustCompile("(?i)[0-9a-f]{16,}|[0-9a-f]{8}-[0-9a-f-]{27,}")

func reviewTitle(o constraints.Obligation, redactor *decision.Redactor) string {
	if o.Ref == "tracking-gap" {
		return "Rule history"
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
	case constraints.SourceSession:
		return "Session rule"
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

func groupReviews(items []constraints.Obligation, labels bool) []RuleReview {
	if len(items) == 0 {
		return nil
	}
	redactor := decision.NewRedactor()
	type key struct{ definition, source, uid, mode, title, reason, next string }
	groups := map[key]int{}
	var reviews []RuleReview
	for _, o := range items {
		if !labels {
			o.Label = ""
			o.Hint = ""
		}
		v := RuleReview{Title: reviewTitle(o, redactor), Outstanding: true, Reason: "Current evidence is missing.", NextStep: "Check the work against this rule and show the result."}
		switch {
		case o.Ref == "tracking-gap":
			v.Reason = "The rule history is incomplete."
			v.NextStep = "Restore the session history and retry verification."
		case o.Outcome == constraints.ObligationSatisfied:
			v.Outstanding = false
			v.Reason = "The last check passed."
			v.NextStep = ""
		case o.Outcome == constraints.ObligationNotApplicable:
			v.Outstanding = false
			v.Reason = "The rule did not apply at the last check."
			v.NextStep = ""
		case o.Prerequisite && o.Outcome == constraints.ObligationViolation:
			v.Reason = "An edit happened without prior approval."
			v.NextStep = "Ask the developer to review the edit."
		case o.Outcome == constraints.ObligationViolation:
			v.Reason = "The last check found a violation."
			v.NextStep = "Correct the work and run the check again."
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
		k := key{o.Definition, o.Source, o.RuleUID, o.Mode, v.Title, v.Reason, v.NextStep}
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
	items := s.FollowThrough.Items
	if len(items) == 0 {
		return nil
	}
	if s.ProjectRoot == "" || constraints.Canonical(s.ProjectRoot) != s.ProjectRoot {
		return groupReviews(items, false)
	}
	ctx, cancel := context.WithTimeout(context.Background(), handoffTimeout)
	defer cancel()
	roots, err := handoffRoots(ctx, &s)
	if err != nil {
		roots = []string{s.ProjectRoot}
	}
	items = append([]constraints.Obligation(nil), items...)
	for _, checkout := range roots {
		if ctx.Err() != nil {
			break
		}
		scope := constraints.ScopeOf(s)
		scope.Checkout = checkout
		root, rows, err := CatalystRulesFor(nil, scope, checkout, "", nil)()
		if err != nil || root != "" && root != checkout {
			continue
		}
		rules := catalystActiveRules(PerCallInput{Scope: scope, Cwd: checkout, Rules: rows, ruleCheckout: root}, s, perCallFrame{})
		for i, o := range items {
			owner := checkout
			if o.Source == constraints.SourcePersonal && o.Owner == constraints.TextHash("") && checkout == s.ProjectRoot {
				owner = ""
			}
			if o.Owner != constraints.TextHash(owner) || o.Ref == "" {
				continue
			}
			for _, r := range rules {
				if o.RuleUID == r.UID && o.Source == r.Source && o.Ref == constraints.ObligationRef(s, r, owner, o.Mode) {
					items[i].Label = r.Label
					items[i].Hint = workflowHint(r.Text)
					items[i].RequiredFile = requiredHandoffFile(r.Text) != ""
					break
				}
			}
		}
	}
	return groupReviews(items, true)
}

func ReviewSummary(reviews []RuleReview) string {
	var lines []string
	for _, r := range reviews {
		title := r.Title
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
