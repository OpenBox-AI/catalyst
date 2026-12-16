package claudecode

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Neither the desktop plan nor a similarly named external tool proves a local
// file mutation, and Core still decides the call. Content capture is off: it
// governs only what leaves the machine, so the local checks still read the
// action and nothing reports withheld evidence.
func TestDesktopPlanHookKeepsCoreGateAndUnknownWriteChecks(t *testing.T) {
	for _, tc := range []struct {
		name, tool string
		coreDeny   bool
	}{
		{name: "plan allowed by core", tool: "mcp__ccd_turn__update_plan"},
		{name: "plan denied by core", tool: "mcp__ccd_turn__update_plan", coreDeny: true},
		{name: "other server plan", tool: "mcp__other__update_plan"},
		{name: "other desktop update", tool: "mcp__ccd_turn__update_file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := alignEnv(t)
			t.Setenv(devconfig.EnvContentCapture, "0")
			if tc.coreDeny {
				url, denying := serveEvaluate(t, `{"verdict":"deny"}`, 200, 0)
				evalCreds(t, url)
				srv = denying
			}
			const sid = "sess-desktop-plan"
			const goal = "inspect the branch and local changes"
			w := seedAlignment(t, sid)
			if _, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error {
				s.Extracted.Goal = constraints.Goal{Text: goal, Status: constraints.GoalActive, Revision: 1}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			traceDir := t.TempDir()
			t.Cleanup(trace.SetDefault(&trace.Writer{Dir: traceDir}))
			input := json.RawMessage(`{"items":[{"content":"Check branch and remote tracking","status":"in_progress"},{"content":"Inspect modified files' diffs","status":"pending"},{"content":"Survey untracked files","status":"pending"},{"content":"Summarize local changes","status":"pending"}],"scope":"first_task"}`)
			const id = "toolu_desktop_plan"
			out := runHookOut(t, "PreToolUse", preToolPayload(sid, w.root, tc.tool, id, input))
			if !slices.ContainsFunc(srv.Inbox(), func(r fakecore.Received) bool { return r.ToolUseID() == id }) {
				t.Fatalf("the call did not reach Core: %q", out)
			}
			state, err := constraints.Load(goalScopeOf(t, sid))
			if err != nil {
				t.Fatal(err)
			}
			if tc.coreDeny {
				decision, reason := denyOf(t, out)
				if decision != ccDecisionDeny || strings.Contains(reason, constraints.ReasonUnsupportedMutation) {
					t.Fatalf("Core denial was not preserved: %q %q", decision, reason)
				}
			} else if !conformance.ContextOnlyToolAllow(out) || strings.Contains(out, "withheld") {
				t.Fatalf("allowed desktop plan wrote %q", out)
			}
			if state.Drift.PendingQuestion != nil || state.Interruptions.Total != 0 {
				t.Fatalf("planning created a local interruption: %+v", state)
			}
		})
	}
}

// undecidedGoalQuiet reports whether a PreToolUse response lets the call
// proceed when the goal check ran but could not decide. The trace keeps that
// finding; the agent, with nothing to act on, is not told. The content capture
// setting never withholds evidence from the local goal check, so the response
// never reports withheld evidence.
func undecidedGoalQuiet(out string) bool {
	return conformance.ToolAllow(out) && !strings.Contains(out, "Goal alignment") && !strings.Contains(out, "withheld")
}
