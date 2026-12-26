package codex

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
)

// The whole correction reaches the agent, for a security rule and for a
// session rule, whether the developer or the agent decides next.
func TestCorrectionReachesTheAgent_Codex(t *testing.T) {
	for _, mode := range []string{"developer", "agent"} {
		t.Run(mode, func(t *testing.T) {
			s := newCodexReviewSession(t, "guided-codex-"+mode)
			if mode == "developer" {
				autonomousOff(t)
			}
			settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
			if _, err := constraints.Update(goalScope(t, s.sid, s.w.root), func(st *constraints.State) error {
				st.Extracted.Goal = constraints.Goal{Text: "Update the weekly report", Status: constraints.GoalActive, Revision: st.Extracted.Goal.Revision + 1}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			for want, event := range map[string]string{
				"Why: The action could show or copy the value of a secret.\nDo this instead: Read the key's name, not its value. Ask the tool that owns the secret for the names that it holds, and let the program read the value itself.\nStill true: The current goal is \"Update the weekly report\".\n":          s.payload("", "Bash", "call-read", map[string]string{"command": "cat ~/.aws/" + "credentials"}),
				"Why: The action breaks a rule that applies to this work.\nDo this instead: Reach the goal in a way that follows the rule. Leave the files and tools that it protects as they are.\nStill true: The current goal is \"Update the weekly report\". This rule applies: \"do not change example-backend": s.backendPatch("", "call-edit", "organization"),
			} {
				out, _ := runHook(t, "PreToolUse", event)
				decision, reason, _ := parsePreToolUse(t, []byte(out))
				if decision != codexDecisionDeny {
					t.Fatalf("not a refusal: %q", out)
				}
				if !strings.Contains(reason, want) {
					t.Errorf("reason = %q\nwant %q", reason, want)
				}
			}
		})
	}
}
