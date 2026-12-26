package muse

import (
	"fmt"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
)

// The whole correction reaches the agent, for a security rule and for a
// session rule, whether the developer or the agent decides next.
func TestCorrectionReachesTheAgent_Muse(t *testing.T) {
	for _, mode := range []string{"developer", "agent"} {
		t.Run(mode, func(t *testing.T) {
			s := newMuseReviewSession(t, "guided-muse-"+mode)
			if mode == "developer" {
				autonomousOff(t)
			}
			settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
			if _, err := constraints.Update(museScope(t, s.sid, s.root), func(st *constraints.State) error {
				st.Extracted.Goal = constraints.Goal{Text: "Update the weekly report", Status: constraints.GoalActive, Revision: st.Extracted.Goal.Revision + 1}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			for want, event := range map[string]string{
				"Why: The action could show or copy the value of a secret.\nDo this instead: Read the key's name, not its value. Ask the tool that owns the secret for the names that it holds, and let the program read the value itself.\nStill true: The current goal is \"Update the weekly report\".\n":         payload("PreToolUse", s.sid, s.root, map[string]any{"tool_name": "bash", "tool_use_id": "call-read", "tool_input": map[string]string{"command": "cat ~/.aws/" + "credentials"}}),
				"Why: The action breaks a rule that applies to this work.\nDo this instead: Reach the goal in a way that follows the rule. Leave the files and tools that it protects as they are.\nStill true: The current goal is \"Update the weekly report\". This rule applies: \"do not change the API client": s.apiEdit(s.sid, "call-edit", "fetch('/v2/login')"),
			} {
				out, _ := runHook(t, "PreToolUse", event)
				reason := denyReasonOf(t, out)
				if !strings.Contains(reason, want) {
					t.Errorf("reason = %q\nwant %q", reason, want)
				}
			}
		})
	}
}

// Muse shortens a long reason from its end. The correction stays whole, and
// so does the question for the developer.
func TestCorrectionSurvivesMusesReasonLimit(t *testing.T) {
	s := newMuseReviewSession(t, "guided-muse-limit")
	autonomousOff(t)
	if _, err := constraints.Update(museScope(t, s.sid, s.root), func(st *constraints.State) error {
		st.Extracted.Goal = constraints.Goal{Text: strings.Repeat(`"\`, 2000), Status: constraints.GoalActive, Revision: st.Extracted.Goal.Revision + 1}
		for i := range 40 {
			constraints.AddConstraint(st, fmt.Sprintf("rule %d: %s", i, strings.Repeat(`"keep" `, 60)), constraints.SourceExtracted)
			id := st.AllConstraints()[len(st.AllConstraints())-1].ID
			if _, err := constraints.EditCheck(st, id, constraints.CheckEdit{Kind: constraints.KindPathScope, Deny: []string{"src/api"}, SetDeny: true}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out, _ := runHook(t, "PreToolUse", s.apiEdit(s.sid, "call-edit", "fetch('/v2/login')"))
	reason := denyReasonOf(t, out)
	if len(reason) > maxReasonBytes || len(out) >= maxStdoutBytes {
		t.Fatalf("%d bytes of reason in %d bytes", len(reason), len(out))
	}
	for _, want := range []string{"Why: The action breaks a rule", "\nDo this instead: Reach the goal in a way that follows the rule.", "\nStill true: The current goal is ", " This rule applies: ", hookflowtest.OnlyCorrected} {
		if !strings.Contains(reason, want) {
			t.Errorf("the limit cut %q from %q", want, reason)
		}
	}
	// The longest correction also stays whole when only the first half of the
	// reason fits.
	if end := strings.Index(reason, "Still true: "); end+800 > maxReasonBytes/2 {
		t.Errorf("the reminder starts at byte %d", end)
	}
	line, _ := outputContract{}.Render("deny", reason+strings.Repeat("\x01", 8000), nil)
	if fitted := denyReasonOf(t, string(line)+"\n"); !strings.Contains(fitted, reason[:strings.Index(reason, "Still true: ")]) {
		t.Errorf("a shortened answer lost the correction: %q", fitted)
	}
}
