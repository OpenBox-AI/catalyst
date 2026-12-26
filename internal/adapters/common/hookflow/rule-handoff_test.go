package hookflow

import (
	"bytes"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
)

func TestHandoffWaitsForUserInput(t *testing.T) {
	for _, msg := range []string{
		"Do you approve this plan? Once approved, I’ll implement it.",
		"Finished.\n**Which file should I use?**",
		"Please provide feedback on the draft.",
		"I’m waiting for your approval before I proceed.",
		"Please clarify which scope you want.",
		"Can I proceed？",
		"Could you approve the plan.",
		"The plan is ready for your approval.",
		"Let me know whether this draft looks right.",
		"I’d appreciate your feedback.",
		"Please let me know what to change.",
		"I need clarification on the scope.",
		"Please share your thoughts.",
	} {
		for _, suffix := range []string{"", "\n" + HandoffMarker} {
			if proposesHandoff(msg + suffix) {
				t.Errorf("input request opened a review: %q", msg+suffix)
			}
		}
	}
	for _, msg := range []string{
		"Finished.", "I finished the guide.",
		"Updated the FAQ question ‘Why?’ and verified it.\n" + HandoffMarker,
		"Fixed /search?q=help.\n" + HandoffMarker,
		"Ready for review.\n" + HandoffMarker,
	} {
		if !proposesHandoff(msg) {
			t.Errorf("missed completion: %q", msg)
		}
	}
}

func TestRuleHandoffRequiresProposalAndKeepsUnresolvedRules(t *testing.T) {
	f := newReminderFixture(t)
	if out, err := exec.Command("git", "-C", f.root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("isolated checkout: %s %v", out, err)
	}
	captureSpawn(t)
	stubModelAvailable(t)
	promptOnce(t, f.scope, "Update the documentation")
	st, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.FollowThrough.Items) == 0 {
		t.Fatal("context delivery did not track a rule")
	}
	for _, o := range st.FollowThrough.Items {
		if !o.Delivered || o.Outcome != constraints.ObligationUnverified {
			t.Fatalf("invalid receipt %+v", o)
		}
	}
	first := st.FollowThrough.Items[0].Ref
	_, err = constraints.Update(f.scope, func(s *constraints.State) error { return constraints.AcknowledgeObligation(s, first) })
	if err != nil {
		t.Fatal(err)
	}
	ev := StopEvent{Scope: f.scope, Hook: "Stop", LastAssistantMessage: "Which file should I edit?"}
	var out bytes.Buffer
	logger := log.New(io.Discard, "", 0)
	stop := func() bool { return RuleHandoffStop(t.Context(), logger, &out, ev) }
	if stop() {
		t.Fatal("held clarification")
	}
	ev.LastAssistantMessage = "Finished.\n" + HandoffMarker
	ev.Hook = "SubagentStop"
	if stop() {
		t.Fatal("held child Stop")
	}
	ev.Hook = "Stop"
	ev.MaxLineBytes = 1
	if stop() || out.Len() != 0 {
		t.Fatal("oversize packet reported as delivered")
	}
	failed, err := constraints.Load(f.scope)
	if err != nil || failed.FollowThrough.PendingRepair != "" || failed.FollowThrough.Pending != "unverified" {
		t.Fatalf("failed delivery lost pending state: %v", err)
	}
	ev.MaxLineBytes = 0
	if !stop() || strings.Contains(out.String(), first) || !strings.Contains(strings.ToLower(out.String()), "evidence") {
		t.Fatalf("repair output %q", out.String())
	}
	out.Reset()
	if stop() || out.Len() != 0 {
		t.Fatalf("repeated hold %q", out.String())
	}
	st, err = constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(constraints.OutstandingObligations(st)) == 0 || st.FollowThrough.Pending == "" {
		t.Fatal("retry cleared handoff")
	}
}

func TestHandoffRechecksRequiredFileAfterCorrection(t *testing.T) {
	f := handoffRulesFixture(t)
	f.editRule(t, planRule, "File `receipt.md` must exist at handoff.", ruleclass.Workflow)
	captureSpawn(t)
	stubModelAvailable(t)
	promptOnce(t, f.scope, "Prepare a handoff receipt")
	s, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	var target string
	_, err = loadWorkflowReminders(f.scope, func(r constraints.ActiveRule, root string, _ catalystClass) string {
		if r.Source == constraints.SourceRepo && r.Label == "plan" {
			target = r.UID
		}
		return ""
	})
	if err != nil || target == "" {
		t.Fatalf("required-file rule unavailable: %v", err)
	}
	check := func(want string) {
		t.Helper()
		if err := RefreshHandoff(t.Context(), &s); err != nil {
			t.Fatal(err)
		}
		for _, o := range s.FollowThrough.Items {
			if o.RuleUID == target && o.Source == constraints.SourceRepo {
				if o.Outcome != want {
					t.Fatalf("outcome %s, want %s", o.Outcome, want)
				}
				return
			}
		}
		t.Fatal("missing repository obligation")
	}
	path := filepath.Join(f.root, "receipt.md")
	check(constraints.ObligationUnverified)
	if err := os.WriteFile(path, []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	check(constraints.ObligationSatisfied)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(constraints.ObligationUnverified)
}
