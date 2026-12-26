package hookflow

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
)

func TestRuleReviewGroupsEquivalentChecksWithoutExposingReceipts(t *testing.T) {
	var s constraints.State
	r := constraints.ActiveRule{UID: constraints.TextHash("uid"), Label: "run-unit-tests", Source: constraints.SourceRepo, RevisionUID: "1"}
	a := constraints.TrackObligation(&s, r, "first", "reminder")
	b := constraints.TrackObligation(&s, r, "second", "reminder")
	items := s.FollowThrough.Items
	reviews := groupReviews(items, true)
	if len(reviews) != 1 || reviews[0].Count != 2 || reviews[0].Refs[0] != a || reviews[0].Refs[1] != b || !reviews[0].Outstanding {
		t.Fatalf("groups %+v", reviews)
	}
	summary := ReviewSummary(reviews)
	for _, want := range []string{"run unit tests", "2 checks", "Current evidence", "show the result"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("missing %q in %s", want, summary)
		}
	}
	for _, secret := range []string{a, b, r.UID, items[0].Definition, items[0].Owner} {
		if strings.Contains(summary, secret) {
			t.Fatalf("identifier leaked: %s", summary)
		}
	}
	items[1].Outcome = constraints.ObligationSatisfied
	if got := groupReviews(items, true); len(got) != 2 || got[1].Outstanding || got[1].NextStep != "" {
		t.Fatalf("hid a different outcome: %+v", got)
	}
	if strings.Contains(ReviewSummary(groupReviews(items, false)), "run unit tests") {
		t.Fatal("private review exposed the rule label")
	}
	for _, unsafe := range []string{a, r.UID, "unsafe\nlabel", "AKIA" + "IOSFODNN7EXAMPLE"} {
		items[0].Label = unsafe
		if got := groupReviews(items, true)[0].Title; got != "Workflow reminder" {
			t.Fatalf("unsafe display label %q", got)
		}
	}
}

func TestRuleReviewHintsAreLocal(t *testing.T) {
	const text = "Scout the codebase before editing private-project"
	o := constraints.Obligation{Hint: workflowHint(text)}
	items := []constraints.Obligation{o}
	got := ReviewSummary(groupReviews(items, true))
	if !strings.Contains(got, "existing code") || strings.Contains(got, "private-project") {
		t.Fatal(got)
	}
	raw, err := json.Marshal(o)
	if err != nil || strings.Contains(string(raw), "existing code") || strings.Contains(ReviewSummary(groupReviews(items, false)), "existing code") {
		t.Fatal("local hint escaped into storage or private feedback")
	}
}

func TestRuleReviewResolvesOnlyCurrentDefinition(t *testing.T) {
	f := handoffRulesFixture(t)
	const text = "File `receipt.md` must exist at handoff."
	f.editRule(t, planRule, text, ruleclass.Workflow)
	s, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := RefreshHandoff(t.Context(), &s); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(s.FollowThrough)
	if err != nil || strings.Contains(string(raw), "plan") || strings.Contains(string(raw), "receipt.md") {
		t.Fatalf("display data persisted: %s (%v)", raw, err)
	}
	s.FollowThrough = constraints.FollowThroughState{}
	if err := json.Unmarshal(raw, &s.FollowThrough); err != nil {
		t.Fatal(err)
	}
	summary := ReviewSummary(SessionRuleReviews(s))
	if !strings.Contains(summary, text+" — Catalyst could not verify the required file.") {
		t.Fatalf("missing file review: %s", summary)
	}
	f.editRule(t, text, planRule, ruleclass.Workflow)
	if strings.Contains(ReviewSummary(SessionRuleReviews(s)), text) {
		t.Fatal("replaced rule supplied a title for an old receipt")
	}
}

func TestRuleReviewConstraintIdentityAndCapture(t *testing.T) {
	f := handoffRulesFixture(t)
	s, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBOX_CONTENT_CAPTURE", "true")
	c := constraints.AddConstraint(&s, strings.Repeat("Preserve the existing schema. ", 12)+"Keep indexes.", constraints.SourceCLI)
	for _, r := range catalystActiveRules(PerCallInput{}, s, perCallFrame{}) {
		if r.UID == c.UID {
			constraints.TrackObligation(&s, r, s.ProjectRoot, "enforced")
		}
	}
	lookup := func() RuleReview {
		t.Helper()
		for _, v := range SessionRuleReviews(s) {
			if v.Source == constraints.SourceSession {
				return v
			}
		}
		t.Fatal("session constraint missing")
		return RuleReview{}
	}
	if v := lookup(); v.Title != c.Text || v.ConstraintID != c.ID || v.Verification != "pending" || v.Applicability != "applies" || !v.Outstanding {
		t.Fatalf("current constraint: %+v", v)
	}
	if strings.Contains(HandoffGapSummary(s), c.Text) {
		t.Fatal("authored instruction escaped into feedback")
	}
	t.Setenv("OPENBOX_CONTENT_CAPTURE", "false")
	if v := lookup(); v.Title != "Session constraint" || v.ConstraintID != c.ID || !strings.Contains(v.Reason, "unavailable") {
		t.Fatalf("capture off: %+v", v)
	}
	t.Setenv("OPENBOX_CONTENT_CAPTURE", "true")
	s.Accepted.Constraints[0].Text = "New replacement text"
	s.Accepted.Constraints[0].Revision++
	if v := lookup(); v.Title != "Session constraint" || v.ConstraintID != "" || v.Applicability != "uncertain" || !v.Outstanding {
		t.Fatalf("stale definition: %+v", v)
	}
}

func TestRuleReviewUnsafeInstructionAndEvidence(t *testing.T) {
	o := constraints.Obligation{Ref: "sample", Source: constraints.SourceSession, Label: "C-12", Trigger: "intent", Acknowledged: true, Delivered: true}
	for _, unsafe := range []string{"AKIA" + "IOSFODNN7EXAMPLE", "hidden\u202ereverse", "one\ntwo", "zero\x00byte"} {
		v := projectReviews([]constraints.Obligation{o}, true, map[string]string{o.Ref: unsafe})[0]
		if v.Title != "Session constraint" || v.ConstraintID != "C-12" || v.Verification != "pending" || !v.Outstanding {
			t.Fatalf("unsafe fallback: %+v", v)
		}
	}
	for _, tc := range []struct {
		trigger, outcome, scope, verification string
		outstanding                           bool
	}{
		{"observed", constraints.ObligationSatisfied, "applies", "verified", false},
		{"uncertain", constraints.ObligationSatisfied, "uncertain", "unverified", true},
		{"uncertain", constraints.ObligationViolation, "applies", "violated", true},
		{"excluded", constraints.ObligationNotApplicable, "not_applicable", "pending", false},
	} {
		o.Trigger, o.Outcome = tc.trigger, tc.outcome
		v := groupReviews([]constraints.Obligation{o}, true)[0]
		if v.Verification != tc.verification || v.Applicability != tc.scope || v.Outstanding != tc.outstanding || v.AppliesBecause == "" {
			t.Fatalf("evidence mismatch: %+v", v)
		}
	}
}

func TestReadinessLiveGoalDoesNotRewritePendingDecision(t *testing.T) {
	f := handoffRulesFixture(t)
	f.editRule(t, planRule, "All UI changes must follow the design system", ruleclass.Workflow)
	s, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	constraints.SetGoal(&s, "Fix a backend timeout")
	if err := RefreshHandoff(t.Context(), &s); err != nil {
		t.Fatal(err)
	}
	initial := len(s.FollowThrough.Items)
	// A goal can change asynchronously between the proposal and Desktop polling.
	s.Extracted.Goal.Text = "Add a UI banner"
	s.FollowThrough.Pending = strings.Repeat("a", 64)
	for _, v := range SessionRuleReviews(s) {
		if v.Source == constraints.SourceRepo && v.Outstanding {
			t.Fatalf("unbound rule added to decision: %+v", v)
		}
	}
	s.FollowThrough.Pending = ""
	for _, v := range SessionRuleReviews(s) {
		if v.Source == constraints.SourceRepo && v.Applicability == "applies" && v.Outstanding && len(s.FollowThrough.Items) == initial {
			return
		}
	}
	t.Fatal("fresh live projection must show UI work without writing the ledger")
}
