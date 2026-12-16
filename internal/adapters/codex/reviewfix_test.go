package codex

import (
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	providerspi "github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// The local gate's own time (here: waiting for an extraction that never
// lands) is spent from the same hook budget the core gate uses, so a slow
// local step followed by a slow core still answers with one deny before
// Codex's ceiling, never a killed hook that lets the tool run.
func TestReviewFix_LocalStepCountsAgainstHookBudget_Codex(t *testing.T) {
	setHookEnv(t)
	f := serveSlowCore(t, 10*time.Second)
	t.Setenv(devconfig.EnvLocalConstraints, "1")
	ceiling := providerspi.HookCeiling{Gating: 3 * time.Second, Other: 3 * time.Second}
	saved := evaluator
	evaluator = newEvaluator(ceiling)
	t.Cleanup(func() { evaluator = saved })

	const sid = "thr-rf-budget"
	w := seedAlignment(t, sid)
	if _, err := constraints.Update(goalScopeOf(t, sid), func(s *constraints.State) error {
		s.PendingExtraction = &constraints.Pending{Prompts: []string{"keep going"}, ToRevision: s.PromptRevision + 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	patch := "*** Begin Patch\n*** Add File: example-fe/src/ok.ts\n+export const ok = 1;\n*** End Patch\n"
	start := time.Now()
	out, _ := runHook(t, "PreToolUse", codexPreTool(sid, w.root, "apply_patch", "call-rf1", map[string]string{"command": patch}))
	elapsed := time.Since(start)

	if elapsed >= ceiling.Gating {
		t.Errorf("hook took %v, want < %v: Codex kills the hook at its ceiling and runs the tool", elapsed, ceiling.Gating)
	}
	assertOneDenyLine(t, []byte(out))
	_ = f
}
