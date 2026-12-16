package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	providerspi "github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// Codex fails OPEN when it kills a hook at its timeout, so the hook's own
// deadline must answer first: whatever core is doing, a gated call gets a
// deny written before the ceiling Codex enforces.

// serveSlowCore points the adapter at a fake core that holds every /evaluate
// answer for delay.
func serveSlowCore(t *testing.T, delay time.Duration) *fakecore.Server {
	t.Helper()
	f := fakecore.New(t, fakecore.Script{Delay: delay})
	t.Setenv("OPENBOX_BASE_URL", f.URL())
	t.Setenv(devconfig.EnvAPIKeyDirect, fakecore.APIKey())
	workloadKey, err := workloadauth.NormalizePrivateKey(fakecore.WorkloadPrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvWorkloadPrivateKey, workloadKey)
	if p, err := devconfig.WorkloadTokenCachePath(); err == nil {
		_ = os.Remove(p)
	}
	return f
}

// runGatedBash runs the PreToolUse gate exactly as RunHook wires it, but with
// an evaluator built for ceiling, and returns stdout and the wall clock.
func runGatedBash(t *testing.T, ceiling providerspi.HookCeiling) ([]byte, time.Duration) {
	t.Helper()
	id := Identity{DeveloperDID: testDID}
	ev := &HookEvent{
		HookEventName: string(HookPreToolUse), SessionID: "s-deadline", Cwd: t.TempDir(),
		PermissionMode: "default", ToolName: bashToolName, ToolUseID: "call-1",
		ToolInput: json.RawMessage(`{"command":"echo hi"}`),
	}
	g := hookflow.EnforceGate{
		Contract:  contract,
		Evaluator: newEvaluator(ceiling),
		Record:    func(decision.Decision, hookflow.ApplyResult) {},
	}
	var out bytes.Buffer
	start := time.Now()
	g.Run(context.Background(), log.New(&nopWriter{}, "", 0), &out, enforceTarget{id: id, mapper: NewMapper(id), ev: ev})
	return out.Bytes(), time.Since(start)
}

func assertOneDenyLine(t *testing.T, out []byte) {
	t.Helper()
	if n := bytes.Count(bytes.TrimRight(out, "\n"), []byte("\n")); len(bytes.TrimSpace(out)) == 0 || n != 0 {
		t.Fatalf("want exactly one stdout line, got %q", out)
	}
	dec, reason, updated := parsePreToolUse(t, out)
	if dec != codexDecisionDeny || reason == "" || updated != nil {
		t.Errorf("want a deny with a reason and no updatedInput, got decision=%q reason=%q updatedInput=%s", dec, reason, updated)
	}
}

// TestEnforceGate_SlowCoreDeniesBeforeCeiling_Codex a core that answers after
// 10 s against a 3 s ceiling: one deny, written before the ceiling.
func TestEnforceGate_SlowCoreDeniesBeforeCeiling_Codex(t *testing.T) {
	isolateEnforce(t)
	f := serveSlowCore(t, 10*time.Second)
	ceiling := providerspi.HookCeiling{Gating: 3 * time.Second, Other: 3 * time.Second}

	out, elapsed := runGatedBash(t, ceiling)

	if elapsed >= ceiling.Gating {
		t.Errorf("gate took %v, want < %v (Codex kills the hook at its ceiling and the tool runs)", elapsed, ceiling.Gating)
	}
	assertOneDenyLine(t, out)
	if f.Hits() == 0 {
		t.Error("the fake core was never asked; the deny did not come from the deadline")
	}
}

// TestEnforceGate_ExhaustedBudgetRendersDeny_Codex a ceiling that leaves no
// evaluation budget at all still renders deny, never an empty proceed: the
// fail-open evaluation decision is tightened by the failure policy before
// anything is written.
func TestEnforceGate_ExhaustedBudgetRendersDeny_Codex(t *testing.T) {
	isolateEnforce(t)
	serveSlowCore(t, 0)
	ceiling := providerspi.HookCeiling{Gating: hookflow.HookBudgetMargin, Other: hookflow.HookBudgetMargin}
	if b := newEvaluator(ceiling).Budget(time.Now(), hookflow.DefaultEvaluationTimeout); b > 0 {
		t.Fatalf("budget = %v, want none left; the case does not exercise exhaustion", b)
	}

	out, _ := runGatedBash(t, ceiling)

	assertOneDenyLine(t, out)
}
