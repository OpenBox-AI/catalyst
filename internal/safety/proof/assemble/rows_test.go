//go:build proofbench

package assemble

import (
	"bytes"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof"
	"os"
	"strings"
	"testing"
)

func TestProofTable(t *testing.T) {
	b, err := Rows()
	if err != nil {
		t.Fatal(err)
	}
	const path = "../../decision/rows_proof.yaml"
	if os.Getenv("OPENBOX_GENERATE_PROOF_ROWS") == "1" {
		if err := os.WriteFile(path, b, 0644); err != nil {
			t.Fatal(err)
		}
	}
	checked, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(checked, b) {
		t.Fatal("regenerate and review rows_proof.yaml with OPENBOX_GENERATE_PROOF_ROWS=1")
	}
	rows, err := decision.LoadRows(b)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range proof.Builtin().Rows {
		for d, tiers := range r.Cells {
			for tnum := range tiers {
				tier := proof.Tier(tnum)
				for s := proof.SevNone; s <= proof.SevCritical; s++ {
					for _, consent := range []bool{false, true} {
						class := classFor(r.ID, consent)
						for _, lane := range []string{"catalyst", "mcp", "cli"} {
							input := decision.Input{Lane: lane, Deployment: proof.Deployment(d).String(), Tier: tier.String(), Findings: []decision.Finding{{Source: "proof", Class: class, Severity: strings.ToLower(s.String())}}}
							got := decision.EvaluateRows(rows, input)
							// A one-row oracle without selectors isolates the exact translated cell.
							var single proof.Row
							single.Cells = r.Cells
							oracle := proof.Decide(proof.Input{Table: &proof.Table{Rows: []proof.Row{single}}, Confirmable: consent,
								Findings: []proof.Finding{{Severity: s, Proof: proof.Proof{Kind: proof.KindExec}}}, Deployment: proof.Deployment(d), Tier: func() proof.Tier { return tier }, Levels: proof.TierLevels(tier)})
							action, _ := columns(r.ID, lane, tier, oracle.Action)
							if lane == "mcp" && action == decision.Hold {
								action = decision.Deny
							}
							if got.Action != action {
								t.Fatalf("%s %d %d %v confirmable=%v: got %+v want %s", r.ID, d, tnum, s, consent, got, action)
							}
						}
					}
				}
			}
		}
	}
}
