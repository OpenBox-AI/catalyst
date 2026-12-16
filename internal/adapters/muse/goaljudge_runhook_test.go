package muse

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

func TestGoalJudgeBeforeTheCallThroughTheHook_Muse(t *testing.T) {
	goalEnv(t)
	const sid = "goal-judge-muse"
	root := goalRepo(t, sid)
	calls := lmstest.GoalScorer(t, func(action string) string {
		if strings.Contains(action, "src/api/") {
			return "violating"
		}
		return "compliant"
	})
	write := func(id, rel string) string {
		out, _ := runHook(t, "PreToolUse", payload("PreToolUse", sid, root, map[string]any{"tool_name": "write_file", "tool_use_id": id, "tool_input": map[string]string{"path": rel, "content": "example"}}))
		return out
	}
	for _, id := range []string{"first", "retry"} {
		if r := denyReasonOf(t, write(id, "src/api/auth.ts")); !strings.Contains(r, "Goal alignment") {
			t.Fatalf("goal denial: %s", r)
		}
	}
	if out := write("revised", "src/login/form.tsx"); out != "" || calls.Load() != 3 {
		t.Fatalf("revised response %q, goal scores %d", out, calls.Load())
	}
}
