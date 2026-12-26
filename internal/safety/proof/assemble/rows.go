// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

//go:build proofbench

package assemble

import (
	"fmt"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof"
	"go.yaml.in/yaml/v3"
)

// Expand each tier cell across the finite severity domain. Only hook
// checkpoints have a confirmation channel. A record ceiling never escalates.
func cellAction(cell proof.Cell, tier proof.Tier, severity proof.Severity, confirmable bool) proof.Action {
	if cell.Ceiling == proof.CeilingRecord {
		return proof.Allow
	}
	if cell.Severity != proof.SevNone {
		severity = cell.Severity
	}
	floor := cell.Floor
	if floor == proof.Confirm && !confirmable {
		floor = proof.Alert
	}
	if cell.Levels {
		floor = proof.Stronger(floor, proof.TierLevels(tier).ActionFor(severity))
	}
	if cell.Ceiling == proof.CeilingAlert {
		return min(floor, proof.Alert)
	}
	return floor
}

// Only the Catalyst lane can ask Jev about an uncertain effect. Its row
// precedes the tier actions of every lane without a live judge.
func columns(id, lane string, tier proof.Tier, a proof.Action) (decision.Action, decision.Action) {
	if id == proof.RowUncertainEffect {
		if lane == "catalyst" {
			return decision.AskJev, decision.AskJev
		}
		if tier == proof.TierStrict {
			return decision.Hold, decision.Warn
		}
		return decision.Warn, decision.Warn
	}
	switch a {
	case proof.Block, proof.Confirm:
		return decision.Hold, decision.Warn
	case proof.Alert:
		return decision.Warn, decision.Warn
	}
	return decision.RecordOnly, decision.RecordOnly
}

// Rows emits only selectors that affect the result. Omitted dimensions
// are wildcards, so every collapsed cell is checked across both deployments,
// all tiers and all severities by the generator test.
func Rows() ([]byte, error) {
	var out []decision.Row
	var fallback proof.Row
	fallback.ID = "severity"
	for d := range fallback.Cells {
		for t := range fallback.Cells[d] {
			fallback.Cells[d][t].Levels = true
		}
	}
	for _, r := range append(append([]proof.Row{}, proof.Builtin().Rows...), fallback) {
		if r.ID == proof.RowUncertainEffect {
			for _, v := range []struct{ lane, tier, suffix string }{{"catalyst", "", "-catalyst"}, {"", "strict", "-strict"}, {}} {
				tier := proof.TierDefault
				if v.tier != "" {
					tier = proof.TierStrict
				}
				row := decision.Row{ID: "proof-" + r.ID + v.suffix, Source: "proof", Lane: v.lane, Class: r.ID, Tier: v.tier, Off: decision.Allow}
				row.Enforce, row.Monitor = columns(r.ID, v.lane, tier, proof.Allow)
				switch row.Enforce {
				case decision.AskJev:
					row.Inconclusive = decision.Warn
				case decision.Hold:
					row.NoReview = decision.Deny
				}
				out = append(out, row)
			}
			continue
		}
		for _, confirmable := range []bool{true, false} {
			class := r.ID
			if !confirmable {
				changed := false
				for _, cells := range r.Cells {
					for _, c := range cells {
						changed = changed || c.Floor == proof.Confirm
					}
				}
				if !changed {
					continue
				}
				class += "-no-confirm"
			}
			for d, cells := range r.Cells {
				deploy := proof.Deployment(d).String()
				if r.Cells[0] == r.Cells[1] {
					if d != 0 {
						continue
					}
					deploy = ""
				}
				for t, cell := range cells {
					tier := proof.Tier(t)
					var bySeverity []decision.Row
					uniform := true
					for s := proof.SevNone; s <= proof.SevCritical; s++ {
						enforce, monitor := columns(r.ID, "", tier, cellAction(cell, tier, s, confirmable))
						row := decision.Row{Source: "proof", Class: class, Deployment: deploy, Tier: tier.String(), Severity: strings.ToLower(s.String()), Enforce: enforce, Monitor: monitor, Off: decision.Allow}
						if enforce == decision.Hold {
							row.NoReview = decision.Deny
						}
						if len(bySeverity) > 0 && (bySeverity[0].Enforce != enforce || bySeverity[0].Monitor != monitor) {
							uniform = false
						}
						bySeverity = append(bySeverity, row)
					}
					if uniform {
						bySeverity = bySeverity[:1]
						bySeverity[0].Severity = ""
					}
					for _, row := range bySeverity {
						row.ID = "proof-" + row.Class
						for _, v := range []string{row.Deployment, row.Tier, row.Severity} {
							if v != "" {
								row.ID += "-" + v
							}
						}
						out = append(out, row)
					}
				}
			}
		}
	}
	var b strings.Builder
	b.WriteString("# Generated from the per-call tier table by TestProofTable. Review policy changes before adoption.\n")
	for _, r := range out {
		// Keep a complete row on one line for policy review.
		var node yaml.Node
		if err := node.Encode(r); err != nil {
			return nil, err
		}
		node.Style = yaml.FlowStyle
		y, err := yaml.Marshal(&node)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "- %s", y)
	}
	return []byte(b.String()), nil
}
