package muse

import (
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/constraintstest"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

func TestDriftConfirmationParity(t *testing.T) {
	// The developer confirmed each lasting answer (the confirmation
	// process itself is covered by cmd/openbox and hookflow tests).
	approvalsigtest.Confirmed(t, false)
	for _, tc := range []struct {
		name, prompt         string
		allow, changed, open bool
	}{
		{"once", "Allow once", true, false, false},
		{"false positive", "This drift warning is wrong", true, false, false},
		{"refusal", "No", false, false, false},
		{"ambiguous", "yes", true, false, true},
		{"scope change", "task", true, true, false},
		{"subagent", "Allow once", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const sid = "parity"
			goalEnv(t)
			root := goalRepo(t, sid)
			scope := museScope(t, sid, root)
			edit := func(id, version string) string {
				out, _ := runHook(t, "PreToolUse", editAuth(sid, root, id, "fetch('/"+version+"/login')"))
				return out
			}
			reply := func(text, agent string) string {
				out, _ := runHook(t, "UserPromptSubmit", payload("UserPromptSubmit", sid, root, map[string]any{"turn_id": "answer-turn", "prompt": text, "subagent_id": agent}))
				return out
			}
			constraintstest.PendingGoalQuestion(t, scope, root, "edit_file", map[string]string{"path": "src/api/auth.ts", "find": "fetch('/login')", "replace": "fetch('/v3/login')"}, "src/api/auth.ts")
			var violate atomic.Bool
			lmstest.GoalScorer(t, func(string) string {
				if violate.Load() {
					return "violating"
				}
				return "compliant"
			})
			before, err := constraints.Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			if len(constraints.PendingDriftQuestions(before)) != 1 {
				t.Fatal("expected one held action")
			}
			prompt := tc.prompt
			if prompt == "task" {
				rel, err := filepath.Rel(before.ProjectRoot, filepath.Join(root, "src/api/auth.ts"))
				if err != nil {
					t.Fatal(err)
				}
				prompt = "include " + filepath.ToSlash(rel) + " in this task"
			}
			agent := ""
			if tc.name == "subagent" {
				agent = "child"
			}
			out := reply(prompt, agent)
			if tc.name != "subagent" && (strings.Contains(out, `"decision":"block"`) || !strings.Contains(out, "additionalContext")) {
				t.Fatalf("confirmation did not reach agent: %s", out)
			}
			after, err := constraints.Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			if (len(constraints.PendingDriftQuestions(after)) > 0) != tc.open {
				t.Fatal("incorrect pending state")
			}
			if (after.EffectiveGoal().Revision != before.EffectiveGoal().Revision) != tc.changed {
				t.Fatal("incorrect goal change")
			}
			retry := edit("retry", "v3")
			denied := strings.Contains(retry, `"permissionDecision":"deny"`)
			if denied == tc.allow {
				t.Fatalf("retry denied=%v want allowed=%v: %s", denied, tc.allow, retry)
			}
			if tc.name == "once" {
				// Historical consent cannot override a fresh independent denial.
				violate.Store(true)
				if again := edit("retry-again", "v3"); !strings.Contains(again, `"permissionDecision":"deny"`) {
					t.Fatalf("the identical call reused a consumed approval: %s", again)
				}
				if other := edit("changed", "v4"); !strings.Contains(other, `"permissionDecision":"deny"`) {
					t.Fatalf("a changed call reused the once answer: %s", other)
				}
			}
		})
	}
}
