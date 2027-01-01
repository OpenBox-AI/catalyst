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
	constraints.SetGoal(&s, "Plan a new feature")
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
		constraints.SetGoal(s, "Plan a new feature")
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

func TestTaskDutyMatchesCurrentWork(t *testing.T) {
	for _, pair := range []struct{ rule, yes, no string }{
		{"All UI work must follow the design system", "Update the UI", "Update the backend"},
		{"All UI work must follow the design system", "Build the frontend", "Fix the login crash"},
		{"All implementation must support macOS and Windows", "Explain and then implement", "Plan a new feature"},
		{"When working on a new feature start from develop", "Add support for SSO", "Diagnose the issue"},
		{"When planning a new feature or bug fix get approval", "Plan a new feature", "Update docs"},
		{"All implementation must support macOS and Windows", "Implement the feature", "Explain the implementation"},
		{"When working on a new feature or bug fix always checkout from develop", "Fix a bug", "Update docs"},
		{"All bugs must be debugged before proposing fixes", "Debug the crash", "Plan a new feature"},
	} {
		if taskDuty(constraints.Goal{}, pair.rule) || !taskDuty(constraints.Goal{Text: pair.yes}, pair.rule) || taskDuty(constraints.Goal{Text: pair.no}, pair.rule) || taskDuty(constraints.Goal{Text: "Explain why handoff displays hashes"}, pair.rule) {
			t.Errorf("task classification for %q", pair.rule)
		}
	}
	for _, text := range []string{"End every task with a summary", "File `proof.md` must exist at handoff.", "Luôn báo cáo kết quả"} {
		if !taskDuty(constraints.Goal{}, text) {
			t.Errorf("lost general duty %q", text)
		}
	}
}

// A request that only asks what is there starts no planning, implementation or
// bug duty. One that also changes something does.
func TestTaskDutyOfAListingRequest(t *testing.T) {
	for _, rule := range []string{
		"When planning for a new feature or bug fixes, always specify the definition of done with expected evidence to prove when finished.",
		"Start a sub-session from the planning session to work on the implementation and have the planning session review the work.",
		"All implementation must be supported for both MacOS and Windows.",
		"Always check every capabilities and features on this product must able to work across all integrated coding agent providers",
		"All bug need to debug to understand the root cause. Then propose a solution to fix the root cause",
	} {
		for _, goal := range []string{"List the files in this project.", "please list the files in this project.", "Count all the tests"} {
			if taskDuty(constraints.Goal{Text: goal}, rule) {
				t.Errorf("%q started %q", goal, rule)
			}
		}
	}
	for _, goal := range []string{"List the files and fix the broken one", "List the files and delete the unused ones", "List view shows the wrong order", "List the files folder in the sidebar and add an icon"} {
		if !taskDuty(constraints.Goal{Text: goal}, "All implementation must support macOS and Windows") {
			t.Errorf("%q lost an implementation duty", goal)
		}
	}
}

func TestHandoffActionOpportunity(t *testing.T) {
	c := catalystClass{class: ruleclass.Workflow}
	r := constraints.ActiveRule{Text: "All UI work must follow the design system", Method: constraints.MethodJudged}
	shape := constraints.CallShape{Kind: constraints.CallChange, Paths: []string{"backend/service.go"}}
	goal := constraints.Goal{Text: "Update the backend"}
	if handoffActionApplies(r, c, shape, goal, true, false) {
		t.Fatal("unrelated backend change")
	}
	shape.Paths = []string{"ui/view.tsx"}
	if !handoffActionApplies(r, c, shape, goal, true, false) {
		t.Fatal("missed UI change")
	}
	shape.UnknownPath = true
	shape.Paths = nil
	if !handoffActionApplies(r, c, shape, goal, true, false) {
		t.Fatal("lost uncertain change")
	}
	shape = constraints.CallShape{Kind: constraints.CallRead}
	if handoffActionApplies(r, c, shape, goal, false, true) {
		t.Fatal("read started a UI duty")
	}
	r.Text = "Ask before reading sensitive files"
	if !handoffActionApplies(r, c, shape, goal, false, true) {
		t.Fatal("missed read duty")
	}
	r.Text = "Confirm access"
	r.Scope = []string{"private/**"}
	if !handoffActionApplies(r, c, shape, goal, false, true) {
		t.Fatal("lost scoped rule")
	}
	r.Scope = nil
	if !handoffActionApplies(r, catalystClass{class: ruleclass.Action, triggers: []string{"git status"}}, shape, goal, false, true) {
		t.Fatal("lost command duty")
	}
}

func TestHandoffKeepsAmbiguousAndChangedWork(t *testing.T) {
	for _, tc := range []struct{ goal, rule string }{
		{"Update authentication to support SSO", "When working on a new feature or bug fix start from develop"},
		{"Address the login crash", "Debug bugs before proposing fixes"},
		{"Can you implement this change?", "All implementation must support macOS and Windows"},
		{"Add support for SSO", "Plan each code change"},
		{"Sửa lỗi đăng nhập", "Debug bugs before proposing fixes"},
	} {
		r := constraints.ActiveRule{Text: tc.rule, Method: constraints.MethodJudged}
		goal := constraints.Goal{Text: tc.goal}
		if !taskDuty(goal, r.Text) {
			t.Errorf("dismissed %q for %q", r.Text, goal.Text)
		}
		shape := constraints.CallShape{Kind: constraints.CallChange, Paths: []string{"src/login.go"}}
		for _, prompt := range []string{tc.goal, "Explain the login code"} {
			if !handoffActionApplies(r, catalystClass{class: ruleclass.Workflow}, shape, constraints.Goal{Text: prompt}, true, false) {
				t.Errorf("ignored actual edit for %q after %q", r.Text, prompt)
			}
		}
	}
}

func TestSpecificWorkflowsStayScopedAfterAnEdit(t *testing.T) {
	for _, tt := range []struct{ goal, rule string }{
		{"Add support for CSV exports", "Debug all bugs before proposing fixes"},
		{"Fix the login crash", "When implementing a new feature, include a walkthrough"},
		{"Update the README", "When planning changes, get feedback on the plan"},
	} {
		goal := constraints.Goal{Text: tt.goal}
		r := constraints.ActiveRule{Text: tt.rule, Method: constraints.MethodJudged}
		shape := constraints.CallShape{Kind: constraints.CallChange, Paths: []string{"src/service.go"}}
		if docsGoal.MatchString(tt.goal) {
			shape.Paths = []string{"README.md"}
		}
		if taskDuty(goal, r.Text) || handoffActionApplies(r, catalystClass{class: ruleclass.Workflow}, shape, goal, true, false) {
			t.Errorf("unrelated workflow %q after %q", tt.rule, tt.goal)
		}
	}
}

func TestHandoffRetiresViolationAfterRemoval(t *testing.T) {
	f := handoffRulesFixture(t)
	s, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	constraints.SetGoal(&s, "Plan a new feature")
	if err := RefreshHandoff(t.Context(), &s); err != nil {
		t.Fatal(err)
	}
	var ref string
	for _, o := range s.FollowThrough.Items {
		if o.Source == constraints.SourceRepo && o.Mode == "reminder" {
			ref = o.Ref
			break
		}
	}
	work := constraints.TextHash("measured")
	if !constraints.ReviseObligationWork(&s, ref, work) || !constraints.ObserveObligation(&s, ref, work, constraints.ObligationViolation) {
		t.Fatal("record violation")
	}
	f.writeRules(t, f.repoFile, "version: 2\nrules:\n  - id: replacement\n    text: Use the design system for UI changes.\n", rulefile.Options{}, map[string]string{"replacement": ruleclass.Workflow})
	for range 2 {
		if err := RefreshHandoff(t.Context(), &s); err != nil {
			t.Fatal(err)
		}
		old := constraints.RetiredViolations(s)
		if len(old) != 1 || old[0].Ref != ref || old[0].Label != "" {
			t.Fatalf("bad retired history: %+v", old)
		}
		if slices.ContainsFunc(constraints.OutstandingObligations(s), func(o constraints.Obligation) bool { return o.Ref == ref }) {
			t.Fatal("removed rule still gates approval")
		}
	}
}
