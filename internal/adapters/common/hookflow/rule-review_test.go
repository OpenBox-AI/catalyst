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
	if !strings.Contains(summary, "plan — Catalyst could not verify the required file.") {
		t.Fatalf("missing file review: %s", summary)
	}
	f.editRule(t, text, planRule, ruleclass.Workflow)
	if strings.Contains(ReviewSummary(SessionRuleReviews(s)), "plan —") {
		t.Fatal("replaced rule supplied a title for an old receipt")
	}
}
