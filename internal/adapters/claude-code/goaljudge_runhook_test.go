package claudecode

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

func TestGoalJudgeBeforeTheCallThroughTheHook_Claude(t *testing.T) {
	for _, mode := range []string{"default", "bypassPermissions"} {
		t.Run(mode, func(t *testing.T) {
			alignEnv(t)
			const sid = "goal-judge-claude"
			root := driftRepo(t, sid)
			calls := lmstest.GoalScorer(t, func(action string) string {
				if strings.Contains(action, "src/api/") {
					return "violating"
				}
				return "compliant"
			})
			write := func(id, rel string) string {
				payload := preToolPayload(sid, root, "Write", id, map[string]string{"file_path": filepath.Join(root, rel), "content": "example"})
				return runHookOut(t, "PreToolUse", strings.TrimSuffix(payload, "}")+`,"permission_mode":"`+mode+`"}`)
			}
			for _, id := range []string{"first", "retry"} {
				decision, reason := denyOf(t, write(id, "src/api/auth.ts"))
				if decision != ccDecisionDeny || !strings.Contains(reason, "Goal alignment") {
					t.Fatalf("goal refusal: %s %s", decision, reason)
				}
			}
			revised := write("revised", "src/components/pages/login/page.tsx")
			if !strings.Contains(revised, "ALLOW") || strings.Contains(revised, "permissionDecision") || calls.Load() != 3 {
				t.Fatalf("revised verdict %s, goal scores %d", revised, calls.Load())
			}
		})
	}
}

func TestGoalJudgeSkipsReadOnlyCommandsAndChecksChanges_Claude(t *testing.T) {
	alignEnv(t)
	const sid = "goal-judge-reads"
	root := driftRepo(t, sid)
	calls := lmstest.GoalScorer(t, func(action string) string {
		if strings.Contains(action, "rm src/api") {
			return "violating"
		}
		return "compliant"
	})
	// A read-only command is never scored against the goal.
	for i, command := range []string{"cat src/api/auth.ts", "grep -r login src", "git log --oneline -3", "ls -la src"} {
		out := runHookOut(t, "PreToolUse", preToolPayload(sid, root, "Bash", fmt.Sprintf("read-%d", i), map[string]string{"command": command}))
		if !strings.Contains(out, "ALLOW") || strings.Contains(out, "permissionDecision") || calls.Load() != 0 {
			t.Fatalf("read %q: %s, scores %d", command, out, calls.Load())
		}
	}
	out := runHookOut(t, "PreToolUse", preToolPayload(sid, root, "Bash", "write", map[string]string{"command": "rm src/api/auth.ts"}))
	if d, r := denyOf(t, out); d != ccDecisionDeny || !strings.Contains(r, "Goal alignment") || calls.Load() != 1 {
		t.Fatalf("write %s, goal scores %d", out, calls.Load())
	}
}
