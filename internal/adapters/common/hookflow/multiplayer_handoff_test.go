package hookflow

import (
	"errors"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// handoffFixture is two sessions in one repository with goal memory on:
// from has a goal and two restrictions, to has started.
func handoffFixture(t *testing.T) (from, to constraints.Scope) {
	t.Helper()
	goalEnv(t, true)
	repo := mpRepo(t)
	from, to = testScope(t, "sess-from", repo), testScope(t, "sess-to", repo)
	if _, err := constraints.Update(from, func(s *constraints.State) error {
		constraints.SetGoal(s, "migrate billing to v2")
		constraints.AddConstraint(s, "don't touch web/", constraints.SourceCLI)
		constraints.AddConstraint(s, "keep the v1 endpoints", constraints.SourceCLI)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return from, to
}

func TestHandoffCopiesTheGoalAndRestrictions(t *testing.T) {
	from, to := handoffFixture(t)
	if _, err := constraints.Update(to, func(s *constraints.State) error {
		constraints.AddConstraint(s, "keep the v1 endpoints", constraints.SourceCLI)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	res, err := ApplyHandoff(from, to)
	if err != nil {
		t.Fatal(err)
	}
	if !res.GoalSet || len(res.Added) != 1 || res.Added[0].Text != "don't touch web/" || res.Already != 1 {
		t.Fatalf("result: %+v", res)
	}
	st, _ := constraints.Load(to)
	if st.EffectiveGoal().Text != "migrate billing to v2" || !st.InjectionPending {
		t.Fatalf("target: goal %q, re-tell owed %v", st.EffectiveGoal().Text, st.InjectionPending)
	}
	// Applying it again changes nothing.
	again, err := ApplyHandoff(from, to)
	if err != nil || len(again.Added) != 0 || again.Already != 2 {
		t.Fatalf("again: %+v %v", again, err)
	}
}

func TestHandoffNeverReplacesAGoalTheDeveloperSet(t *testing.T) {
	from, to := handoffFixture(t)
	if _, err := constraints.Update(to, func(s *constraints.State) error {
		constraints.SetGoal(s, "write the release notes")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	res, err := ApplyHandoff(from, to)
	if err != nil {
		t.Fatal(err)
	}
	if res.GoalSet || res.KeptGoal != "write the release notes" {
		t.Fatalf("result: %+v", res)
	}
	if st, _ := constraints.Load(to); st.EffectiveGoal().Text != "write the release notes" {
		t.Fatalf("goal replaced: %q", st.EffectiveGoal().Text)
	}
}

func TestHandoffFromAnEmptySessionIsRefused(t *testing.T) {
	goalEnv(t, true)
	repo := mpRepo(t)
	from, to := testScope(t, "empty", repo), testScope(t, "to", repo)
	if _, err := constraints.Update(from, func(*constraints.State) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyHandoff(from, to); !errors.Is(err, ErrNothingToHandOff) {
		t.Fatalf("err %v", err)
	}
	if _, err := ApplyHandoff(from, from); err == nil {
		t.Fatal("a session handed off to itself")
	}
}
