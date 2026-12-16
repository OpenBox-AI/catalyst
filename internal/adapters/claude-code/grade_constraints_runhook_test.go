package claudecode

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
)

// TestConstraintsGradeConformance drives the real RunHook through one call
// per evidence grade on the authored-constraint path, asserted on the
// stdout Claude Code reads:
//   - proven: an Edit inside a denied directory is denied with the
//     constraint quoted;
//   - unknown: a shell write in a directory known only at run time holds
//     the action because its repository rules cannot be verified;
//   - inferred: an MCP tool whose name reads like a write, with no path
//     in its input, is not denied.
func TestConstraintsGradeConformance(t *testing.T) {
	alignEnv(t)
	t.Setenv(devconfig.EnvContentCapture, "1")
	const sid = "sess-grade-constraints"
	w := seedAlignment(t, sid)

	if decision, reason := denyOf(t, runHookOut(t, "PreToolUse", w.backendEdit(sid, "toolu_p"))); decision != ccDecisionDeny ||
		!strings.Contains(reason, "C-2") || !strings.Contains(reason, "do not change example-backend") {
		t.Fatalf("proven: %q %q", decision, reason)
	}

	shell := func(id, command string) string {
		return preToolPayload(sid, w.root, "Bash", id, map[string]string{"command": command})
	}
	for _, id := range []string{"toolu_u1", "toolu_u2"} {
		if out := runHookOut(t, "PreToolUse", shell(id, `cd "$WORKDIR" && echo hi > $OUT`)); !conformance.ToolDenial(out, "rule files could not be verified") {
			t.Fatalf("unknown target %s bypassed rule discovery: %q", id, out)
		}
	}

	mcp := preToolPayload(sid, w.root, "mcp__docs__update_page", "toolu_i", map[string]string{"title": "x"})
	if out := runHookOut(t, "PreToolUse", mcp); denied(t, out) {
		t.Fatalf("inferred: denied %q", out)
	}
}

// With capture disabled the local goal check still reads the action: an
// undecided answer lets a proven edit proceed to Core without a goal warning, even
// under the block policy, and an inferred external action passes. An
// unidentified checkout still holds independently.
func TestDriftGradeConformance(t *testing.T) {
	core, _ := alignEnv(t)
	goalScores := lmstest.GoalScorer(t, func(string) string { return "insufficient" })
	t.Setenv(devconfig.EnvContentCapture, "0")
	const sid = "sess-grade-drift"
	fe := driftRepo(t, sid)
	reachedCore := func(id string) bool {
		return slices.ContainsFunc(core.Inbox(), func(r fakecore.Received) bool { return r.ToolUseID() == id })
	}

	out := runHookOut(t, "PreToolUse", preToolPayload(sid, fe, "Edit", "toolu_p",
		map[string]string{"file_path": filepath.Join(fe, "src/api/auth.ts"), "old_string": "'/login'", "new_string": "'/v2/login'"}))
	if got := goalScores.Load(); got != 1 {
		t.Fatalf("goal scores for the edit = %d, want 1", got)
	}
	if !undecidedGoalQuiet(out) || !reachedCore("toolu_p") {
		t.Fatalf("undecided goal: %s", out)
	}
	out = runHookOut(t, "PreToolUse", preToolPayload(sid, fe, "Bash", "toolu_u", map[string]string{"command": `cd "$WORKDIR" && echo hi > $OUT`}))
	if !conformance.ToolDenial(out, "rule files could not be verified") || strings.Contains(out, "withheld") || reachedCore("toolu_u") {
		t.Fatalf("unknown: %q", out)
	}
	for _, id := range []string{"toolu_i1", "toolu_i2"} {
		out := runHookOut(t, "PreToolUse", preToolPayload(sid, fe, "mcp__docs__update_page", id, map[string]string{"title": "x"}))
		if !conformance.ContextOnlyToolAllow(out) || strings.Contains(out, "withheld") || !reachedCore(id) {
			t.Fatalf("inferred %s: %q", id, out)
		}
	}
}

// denied reports whether PreToolUse stdout denies the call; a call that
// goes on may print nothing at all.
func denied(t *testing.T, out string) bool {
	t.Helper()
	if strings.TrimSpace(out) == "" {
		return false
	}
	decision, _ := denyOf(t, out)
	return decision == ccDecisionDeny
}
