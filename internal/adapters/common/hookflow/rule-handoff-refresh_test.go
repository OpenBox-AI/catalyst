package hookflow

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

func handoffRulesFixture(t *testing.T) reminderFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LOCALAPPDATA", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	f := newReminderFixture(t)
	if out, err := exec.Command("git", "-C", f.root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	// Git repositories resolve rules in the private common directory. Compile
	// and classify the fixture at precisely the path the native resolver reads.
	var err error
	f.repoFile, err = localcore.PrepareRepoRulePath(f.root)
	if err != nil {
		t.Fatal(err)
	}
	f.writeRules(t, f.repoFile, reminderRepoRules, rulefile.Options{}, map[string]string{"plan": ruleclass.Workflow, "pr": ruleclass.Action, "no-skip": ruleclass.Workflow, "legacy": ruleclass.Workflow})
	return f
}

func TestRefreshHandoffReconcilesRuleAddReplaceRemove(t *testing.T) {
	f := handoffRulesFixture(t)
	s, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	refresh := func() {
		t.Helper()
		if err := RefreshHandoff(t.Context(), &s); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	i := slices.IndexFunc(s.FollowThrough.Items, func(o constraints.Obligation) bool { return o.Source == constraints.SourceRepo && o.Mode == "reminder" })
	if i < 0 {
		t.Fatal("unobserved workflow rule absent at handoff")
	}
	old := s.FollowThrough.Items[i]
	if err := constraints.AcknowledgeObligation(&s, old.Ref); err != nil {
		t.Fatal(err)
	}
	f.editRule(t, planRule, "File `updated.txt` must exist at handoff.", ruleclass.Workflow)
	refresh()
	i = slices.IndexFunc(s.FollowThrough.Items, func(o constraints.Obligation) bool { return o.RuleUID == old.RuleUID })
	if i < 0 || s.FollowThrough.Items[i].Ref == old.Ref || s.FollowThrough.Items[i].Acknowledged || constraints.AcknowledgeObligation(&s, old.Ref) == nil {
		t.Fatal("changed rule inherited prior reference")
	}
	if err := os.WriteFile(f.repoFile, []byte("bad: ["), 0600); err != nil {
		t.Fatal(err)
	}
	if err := RefreshHandoff(t.Context(), &s); err == nil || s.FollowThrough.Snapshot != "" {
		t.Fatal("unreadable rules became a clean handoff")
	}
	f.writeRules(t, f.repoFile, "version: 2\nrules:\n  - id: replacement\n    text: File `new.md` must exist at handoff.\n", rulefile.Options{}, map[string]string{"replacement": ruleclass.Workflow})
	refresh()
	if slices.ContainsFunc(s.FollowThrough.Items, func(o constraints.Obligation) bool { return o.RuleUID == old.RuleUID }) {
		t.Fatal("removed rule still pending")
	}
	if !slices.ContainsFunc(s.FollowThrough.Items, func(o constraints.Obligation) bool {
		return o.Source == constraints.SourceRepo && o.Outcome == constraints.ObligationUnverified
	}) {
		t.Fatal("missing replacement obligation")
	}
}

func TestExplicitHandoffRemeasuresEvidenceBeforeRebinding(t *testing.T) {
	f := handoffRulesFixture(t)
	var uid string
	_, err := constraints.Update(f.scope, func(s *constraints.State) error {
		constraints.SetGoal(s, "Prepare the project")
		if err := RefreshHandoff(t.Context(), s); err != nil {
			return err
		}
		for _, o := range s.FollowThrough.Items {
			if o.Source == constraints.SourceRepo && o.Mode == "reminder" {
				uid = o.RuleUID
				constraints.ReviseObligationWork(s, o.Ref, s.FollowThrough.Snapshot)
				if !constraints.ObserveObligation(s, o.Ref, s.FollowThrough.Snapshot, constraints.ObligationSatisfied) {
					t.Fatal("could not sign fixture observation")
				}
				break
			}
		}
		return nil
	})
	if err != nil || uid == "" {
		t.Fatalf("source: %v", err)
	}
	transfer := func(id, want string) {
		t.Helper()
		to := f.scope
		to.SessionID = id
		if _, err := ApplyHandoff(f.scope, to); err != nil {
			t.Fatal(err)
		}
		s, err := constraints.Load(to)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range s.FollowThrough.Items {
			if o.RuleUID == uid {
				if o.Outcome != want || o.Delivered || o.Acknowledged || s.FollowThrough.Grant != nil {
					t.Fatalf("transferred %+v", o)
				}
				return
			}
		}
		t.Fatal("missing obligation after transfer")
	}
	// The same checkout fingerprint is not a fresh observation of this duty.
	transfer("same-tree", constraints.ObligationUnverified)
	if err := os.WriteFile(filepath.Join(f.root, "changed"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	transfer("changed-tree", constraints.ObligationUnverified)
}

func TestHandoffContentRemeasuredEachTimeUnderCurrentCapture(t *testing.T) {
	f := handoffRulesFixture(t)
	f.editRule(t, planRule, "File `report.md` must contain `Verified` at handoff.", ruleclass.Workflow)
	if f.scope.Provider == "codex" {
		st, err := sessionstate.StoreFor(f.scope.Provider)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.PinRecording(f.scope.SessionID, sessionstate.RecordSession); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(devconfig.EnvContentCapture, "true")
	path := filepath.Join(f.root, "report.md")
	if err := os.WriteFile(path, []byte("Verified"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	var ref string
	check := func(private bool, want string) {
		t.Helper()
		if err := refreshHandoff(t.Context(), &s, private, true); err != nil {
			t.Fatal(err)
		}
		if ref == "" {
			for _, o := range s.FollowThrough.Items {
				if o.Source == constraints.SourceRepo && o.Mode == "reminder" && o.Outcome == constraints.ObligationSatisfied {
					ref = o.Ref
					break
				}
			}
		}
		if ref == "" {
			t.Fatal("missing directly measured content obligation")
		}
		pos := slices.IndexFunc(s.FollowThrough.Items, func(o constraints.Obligation) bool { return o.Ref == ref })
		if pos < 0 || s.FollowThrough.Items[pos].Outcome != want {
			t.Fatalf("expected %s for named file, got %+v", want, s.FollowThrough.Items)
		}
		gap := slices.ContainsFunc(constraints.OutstandingObligations(s), func(o constraints.Obligation) bool { return o.Ref == ref })
		if gap == (want == constraints.ObligationSatisfied) {
			t.Fatalf("incorrect fresh measurement: %s gap=%v", want, gap)
		}
	}
	check(false, constraints.ObligationSatisfied)
	check(true, constraints.ObligationUnverified)
	t.Setenv(devconfig.EnvContentCapture, "false")
	check(false, constraints.ObligationUnverified)
	t.Setenv(devconfig.EnvContentCapture, "true")
	check(false, constraints.ObligationSatisfied)
	if err := os.WriteFile(path, []byte("Modified"), 0600); err != nil {
		t.Fatal(err)
	}
	check(false, constraints.ObligationViolation)
}

func TestTransferredFileDutyRequiresFreshDestinationMeasurement(t *testing.T) {
	f := handoffRulesFixture(t)
	f.editRule(t, planRule, "File `handoff.md` must exist at handoff.", ruleclass.Workflow)
	_, err := constraints.Update(f.scope, func(s *constraints.State) error {
		constraints.SetGoal(s, "Prepare the release")
		return RefreshHandoff(t.Context(), s)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "handoff.md"), []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	to := f.scope
	to.SessionID = "destination"
	if _, err := ApplyHandoff(f.scope, to); err != nil {
		t.Fatal(err)
	}
	s, err := constraints.Load(to)
	if err != nil {
		t.Fatal(err)
	}
	var ref string
	for _, o := range s.FollowThrough.Items {
		if o.Source == constraints.SourceRepo && o.Outcome == constraints.ObligationSatisfied {
			ref = o.Ref
			break
		}
	}
	if ref == "" {
		t.Fatal("destination did not measure the newly created file")
	}
	hasGap := func() bool {
		return slices.ContainsFunc(constraints.OutstandingObligations(s), func(o constraints.Obligation) bool { return o.Ref == ref })
	}
	if !hasGap() {
		t.Fatal("persisted destination observation authorized another handoff")
	}
	if err := RefreshHandoff(t.Context(), &s); err != nil || hasGap() {
		t.Fatalf("destination did not recheck file: %v", err)
	}
	if err := os.Remove(filepath.Join(f.root, "handoff.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyHandoff(f.scope, to); err != nil {
		t.Fatal(err)
	}
	s, err = constraints.Load(to)
	if err != nil {
		t.Fatal(err)
	}
	if !hasGap() || slices.ContainsFunc(s.FollowThrough.Items, func(o constraints.Obligation) bool {
		return o.Ref == ref && o.Outcome == constraints.ObligationSatisfied
	}) {
		t.Fatal("repeat transfer retained stale file observation")
	}
}
