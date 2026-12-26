//go:build proofbench

package assemble

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof"
)

// The fixture contains only structural outputs from the shell subset of
// the connector parity corpus. It exercises the mapping independently of
// the reader, with neither command strings nor filesystem access.
func TestToolProjectionParity(t *testing.T) {
	data, err := os.ReadFile("testdata/tool-projections.json")
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]decision.Finding
	if err := json.Unmarshal(data, &calls); err != nil || len(calls) != 126 {
		t.Fatalf("tool projections: %d calls, %v", len(calls), err)
	}
	total := 0
	for i, call := range calls {
		total += len(call)
		for _, tier := range []proof.Tier{proof.TierPermissive, proof.TierDefault, proof.TierStrict} {
			for _, deployment := range []proof.Deployment{0, 1} {
				in := decision.Input{Lane: "catalyst", Tier: tier.String(), Deployment: deployment.String()}
				want := decision.Allow
				for _, f := range call {
					f.Source = "proof"
					f.Check = "threat"
					f, err = projectFinding(f)
					if err != nil {
						t.Fatalf("call %d: %v", i, err)
					}
					in.Findings = append(in.Findings, f)
					w := f.Observation
					rule, ok := selectorName(w.Selector)
					if !ok {
						t.Fatalf("call %d: invalid selector", i)
					}
					p := proof.Proof{Kind: proof.ProofKind(w.Kind), Target: proof.TargetClass(w.Target), Certainty: proof.Certainty(w.Certainty), Set: w.Set, LinkTo: w.LinkTo, Flow: proof.ReadFlow(w.Flow), Reach: f.Reach}
					result := proof.Decide(proof.Input{Surface: proof.SurfaceTool, Confirmable: true, Deployment: deployment, Tier: func() proof.Tier { return tier }, Levels: proof.TierLevels(tier), Findings: []proof.Finding{{RuleID: rule, Severity: proof.ParseSeverity(f.Severity), Proof: p}}})
					// Map each cell before ranking. A concurrent hard hold wins over
					// an uncertainty, and the model cannot clear a separate warning.
					switch {
					case want == decision.Hold:
					case p.IsUncertainEffect():
						want = decision.AskJev
					case result.Action == proof.Block || result.Action == proof.Confirm:
						want = decision.Hold
					case want == decision.AskJev:
					case result.Action == proof.Alert:
						want = decision.Warn
					case want == decision.Allow:
						want = decision.RecordOnly
					}
				}
				if got := decision.Evaluate(in); got.Action != want {
					t.Errorf("call %d %s %s: %s (%s), want %s", i, in.Tier, in.Deployment, got.Action, got.RowID, want)
				}
			}
		}
	}
	if total != 111 {
		t.Fatalf("unexpected projection count: %d", total)
	}
}
