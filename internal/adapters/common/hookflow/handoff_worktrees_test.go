package hookflow

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
)

func TestHandoffLinkedCheckout(t *testing.T) {
	for _, provider := range []string{"claude-code", "codex", "muse"} {
		t.Run(provider, func(t *testing.T) {
			f := handoffRulesFixture(t)
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-C", f.root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%s: %v", out, err)
				}
			}
			git("commit", "-qm", "initial", "--allow-empty")
			linked := filepath.Join(t.TempDir(), "linked checkout")
			git("worktree", "add", "--detach", "-q", linked)
			linked = constraints.Canonical(linked)
			f.editRule(t, planRule, "File `proof.txt` must exist at handoff.", ruleclass.Workflow)
			s, err := constraints.Load(f.scope)
			if err != nil {
				t.Fatal(err)
			}
			s.Tool = provider
			refresh := func() {
				t.Helper()
				if err := RefreshHandoff(t.Context(), &s); err != nil {
					t.Fatal(err)
				}
			}
			refresh()
			gate := OrgGate{Scope: constraints.ScopeOf(s), Cwd: linked}
			rows, err := gate.catalystRulesAt(linked)
			if err != nil {
				t.Fatal(err)
			}
			var linkedRef string
			for _, r := range catalystActiveRules(PerCallInput{Scope: gate.Scope, Cwd: linked, Rules: rows, ruleCheckout: linked}, s, perCallFrame{}) {
				if r.Source == constraints.SourceRepo && r.Label == "plan" {
					linkedRef = constraints.TrackObligation(&s, r, linked, "reminder")
				}
			}
			if linkedRef == "" {
				t.Fatal("missing linked rule")
			}
			write := func(root, body string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(root, "proof.txt"), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(f.root, "primary")
			refresh()
			check := func(want string) {
				t.Helper()
				for _, o := range s.FollowThrough.Items {
					if o.Ref == linkedRef {
						if o.Outcome != want {
							t.Fatalf("linked outcome %s, want %s", o.Outcome, want)
						}
						return
					}
				}
				t.Fatal("lost linked receipt")
			}
			check(constraints.ObligationUnverified)
			write(linked, "linked")
			refresh()
			check(constraints.ObligationSatisfied)
			binding := constraints.HandoffBinding(s)
			refresh()
			if binding == "" || constraints.HandoffBinding(s) != binding {
				t.Fatal("unstable handoff")
			}
			for _, root := range []string{linked, f.root} {
				if err := os.WriteFile(filepath.Join(root, "independent.txt"), []byte("new"), 0600); err != nil {
					t.Fatal(err)
				}
				refresh()
				check(constraints.ObligationSatisfied)
				if constraints.HandoffBinding(s) == binding {
					t.Fatal("unrelated file edit did not change binding")
				}
				binding = constraints.HandoffBinding(s)
			}
			// The owner must be resolved again even if a new checkout at the
			// same path contains the exact bytes that satisfied the rule.
			moved := linked + "-moved"
			if err := os.Rename(linked, moved); err != nil {
				t.Fatal(err)
			}
			git("init", "-q", linked)
			write(linked, "linked")
			if err := os.WriteFile(filepath.Join(linked, "independent.txt"), []byte("new"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := RefreshHandoff(t.Context(), &s); err == nil || s.FollowThrough.Snapshot != "" {
				t.Fatal("unrelated repository at the tracked path was accepted")
			}
			if err := os.Rename(linked, linked+"-other"); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(moved, linked); err != nil {
				t.Fatal(err)
			}
			refresh()
			git("worktree", "remove", "--force", linked)
			if err := RefreshHandoff(t.Context(), &s); err == nil || s.FollowThrough.Snapshot != "" {
				t.Fatal("missing worktree was accepted")
			}
		})
	}
}
