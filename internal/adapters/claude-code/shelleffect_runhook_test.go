package claudecode

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

// Read-only shell commands never reach the goal check. A command with unknown
// effects is still judged against the goal before use; an undecided answer
// lets it proceed with a warning, even under the block policy.
func TestDriftReadsShellEffect(t *testing.T) {
	core, _ := alignEnv(t)
	calls := lmstest.GoalScorer(t, func(action string) string {
		if strings.Contains(action, "| sh") {
			return "insufficient"
		}
		return "compliant"
	})
	const sid = "sess-shell-effect"
	fe := driftRepo(t, sid)
	bash := func(id, command string) string {
		return runHookOut(t, "PreToolUse", preToolPayload(sid, fe, "Bash", id, map[string]string{"command": command}))
	}
	reachedCore := func(id string) bool {
		return slices.ContainsFunc(core.Inbox(), func(r fakecore.Received) bool { return r.ToolUseID() == id })
	}
	for i, cmd := range []string{"git log --oneline -5", "git status --short", "git diff HEAD -- src && cat src/api/auth.ts | wc -l"} {
		id := "toolu_r" + string(rune('a'+i))
		out := bash(id, cmd)
		if !conformance.ToolAllow(out) || strings.Contains(out, "Goal alignment") || calls.Load() != 0 || !reachedCore(id) {
			t.Fatalf("%s: a read was checked against the goal: %q, goal scores %d", cmd, out, calls.Load())
		}
	}
	out := bash("toolu_sh", "cat "+filepath.Join(fe, "x")+" | sh")
	// Code the command does not contain runs in its directory: a possible
	// change there, checked against the goal's area. Jev cannot decide it,
	// so the finding is recorded without warning the agent.
	if !conformance.ToolAllow(out) || strings.Contains(out, "Goal alignment") ||
		strings.Contains(out, "Review is required") || calls.Load() != 1 || !reachedCore("toolu_sh") {
		t.Fatalf("unknown script effects were not judged quietly: %q, goal scores %d", out, calls.Load())
	}
}
