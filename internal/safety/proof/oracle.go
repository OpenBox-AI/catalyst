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

package proof

// Decide is the one decision function. The order, documented once:
//
//  1. Each finding's row in the table (by its proof) gives its cell for
//     the deployment and the tier: a floor action, a ceiling (record: the
//     finding never moves the verdict; alert: an alert at most), the
//     severity it maps with, and whether it still maps by its severity.
//  2. The truncated row's cell is replaced by guardrail.cascade.unknown when
//     that is set; under the Secure Client integration only rows marked
//     secure_client apply.
//  3. The findings that map by severity give the levels' action for the
//     highest enforcing severity; alert-ceiling cells add at most an
//     alert; record-ceiling cells add nothing.
//  4. The verdict is the strongest of the floors and the levels' action.
func Decide(in Input) Output {
	table := in.Table
	if table == nil {
		table = Builtin()
	}
	tierOf := lazyTier(in.Tier)
	packTierOf := tierOf
	if in.PackTier != nil {
		packTierOf = lazyTier(in.PackTier)
	}
	unknownSet := false
	var unknown Action
	unknownRead := false
	// unknownConfirm: guardrail.cascade.unknown set a confirm floor (the
	// operator's choice: the hook's own fallback where the agent cannot
	// ask, as in 1.0.10).
	unknownConfirm := false

	var out Output
	floor := Allow
	var floorRules []int
	var enforce, alertOnly Severity
	var levelRules []struct {
		index   int
		sev     Severity
		ceiling Ceiling
	}
	var verdictSev Severity
	for index, f := range in.Findings {
		mapsBySeverity := true
		sev := f.Severity
		ceiling := CeilingNone
		if row := table.match(f, in.Surface, in.SecureClient); row != nil {
			tier := tierOf
			if row.PackTier {
				tier = packTierOf
			}
			cell := row.cell(in.Deployment, tier)
			fromUnknown := false
			if row.Unknown {
				if !unknownRead {
					if in.Unknown != nil {
						unknown, unknownSet = in.Unknown()
					}
					unknownRead = true
				}
				if unknownSet {
					cell = Cell{Floor: unknown, Severity: cell.Severity}
					fromUnknown = true
				}
			}
			if cell.Ceiling == CeilingRecord {
				continue
			}
			ceiling = cell.Ceiling
			if cell.Severity != SevNone {
				sev = cell.Severity
			}
			floorOf := cell.Floor
			if ceiling == CeilingAlert || floorOf == Confirm && !fromUnknown && !in.Confirmable {
				floorOf = min(floorOf, Alert)
			}
			if floorOf == Confirm && fromUnknown {
				unknownConfirm = true
			}
			if floorOf > Allow {
				if floorOf > floor {
					floor = floorOf
					floorRules = floorRules[:0]
				}
				if floorOf == floor {
					floorRules = append(floorRules, index)
				}
			}
			mapsBySeverity = cell.Levels
		}
		verdictSev = max(verdictSev, sev)
		if !mapsBySeverity {
			continue
		}
		switch ceiling {
		case CeilingNone:
			enforce = max(enforce, sev)
		case CeilingAlert:
			alertOnly = max(alertOnly, sev)
		}
		levelRules = append(levelRules, struct {
			index   int
			sev     Severity
			ceiling Ceiling
		}{index, sev, ceiling})
	}
	levels := Allow
	if enforce > SevNone {
		levels = in.Levels.ActionFor(enforce)
	}
	if alertOnly > SevNone {
		levels = Stronger(levels, min(in.Levels.ActionFor(alertOnly), Alert))
	}
	out.Action = Stronger(floor, levels)
	out.Severity = verdictSev
	out.FloorConfirm = out.Action == Confirm && levels < Confirm && !unknownConfirm
	if out.Action == Allow {
		return out
	}
	// A finding is named once, in input order, when its floor or its
	// severity set the action.
	named := make([]bool, len(in.Findings))
	if floor == out.Action {
		for _, i := range floorRules {
			named[i] = true
		}
	}
	if levels == out.Action {
		for _, r := range levelRules {
			if r.ceiling == CeilingNone && r.sev == enforce || r.ceiling == CeilingAlert && r.sev == alertOnly {
				named[r.index] = true
			}
		}
	}
	for i, ok := range named {
		if ok {
			out.RuleIDs = append(out.RuleIDs, in.Findings[i].RuleID)
		}
	}
	return out
}

func lazyTier(read func() Tier) func() Tier {
	var t Tier
	done := false
	return func() Tier {
		if !done {
			if read != nil {
				t = read()
			}
			done = true
		}
		return t
	}
}
