package codex

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

func TestGoalJudgeBeforeTheCallThroughTheHook_Codex(t *testing.T) {
	alignEnv(t)
	const sid = "goal-judge-codex"
	root := driftRepoAt(t, t.TempDir(), sid)
	calls := lmstest.GoalScorer(t, func(action string) string {
		if strings.Contains(action, "src/api/") {
			return "violating"
		}
		return "compliant"
	})
	write := func(id, rel string) string {
		out, _ := runHook(t, "PreToolUse", codexPreTool(sid, root, "apply_patch", id, goalPatch(rel)))
		return out
	}
	for _, id := range []string{"first", "retry"} {
		out := write(id, "src/api/auth.ts")
		if !json.Valid([]byte(out)) || !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "Goal alignment") {
			t.Fatalf("goal refusal: %s", out)
		}
	}
	if out := write("revised", "src/components/pages/login/form.tsx"); !json.Valid([]byte(out)) || !strings.Contains(out, "ALLOW") || strings.Contains(out, "permissionDecision") || calls.Load() != 3 {
		t.Fatalf("revised response %q, goal scores %d", out, calls.Load())
	}
}

// An unavailable goal checker made no decision. Even under the block policy
// the change proceeds, and the warning says why the goal was not checked.
func TestGoalJudgeUnavailableExplainsFallback_Codex(t *testing.T) {
	core, _ := alignEnv(t)
	const sid = "goal-judge-codex-coverage"
	root := driftRepoAt(t, t.TempDir(), sid)
	calls := lmstest.GoalScorer(t, func(string) string { return "" })
	out, _ := runHook(t, "PreToolUse", codexPreTool(sid, root, "apply_patch", "missing", goalPatch("src/components/pages/login/form.tsx")))
	if !conformance.ContextOnlyToolAllow(out) ||
		!strings.Contains(out, "ALLOW — Goal alignment: Jev evaluation failed (checker unavailable). The action proceeds with this warning.") ||
		strings.Contains(out, "Review is required") || strings.Contains(out, "catalyst-review") || calls.Load() != 1 {
		t.Fatalf("unavailable goal response %s, goal scores %d", out, calls.Load())
	}
	if !slices.ContainsFunc(core.Inbox(), func(r fakecore.Received) bool { return r.ToolUseID() == "missing" }) {
		t.Fatal("the unchecked change did not reach Core")
	}
}

func goalPatch(rel string) map[string]string {
	return map[string]string{"command": "*** Begin Patch\n*** Add File: " + rel + "\n+export const x = 1\n*** End Patch\n"}
}
