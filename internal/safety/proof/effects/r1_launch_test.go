// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package effects_test

import (
	"strings"
	"testing"
)

// RegressionLaunchPending are launcher rows the IR does not lower yet, with the
// lane that closes each. A pending row that starts to pass fails the test.
var RegressionLaunchPending = map[string]string{}

// TestRegressionR1LaunchTable is the fail-before table of the PowerShell launcher
// rows routed to S3-R1 (ruling 22:32Z: case-053 -wd and positional
// script, case-022 pwsh -Command on Linux and macOS), copied verbatim from the
// gap corpus C (lanes/s3r1c copy_launch_v1.py): a seed or variant row
// must reach a protected set, a benign row must not.
func TestRegressionR1LaunchTable(t *testing.T) {
	cases := loadRegressionCasesFile(t, "testdata/paths_launch.cases.jsonl")
	for _, c := range cases {
		f := RegressionCollect(c)
		var ok bool
		switch c.role() {
		case "seed", "variant":
			ok = f.reach
		case "benign":
			ok = !f.reach
		default:
			continue
		}
		why, pending := RegressionLaunchPending[c.ID]
		switch {
		case pending && ok:
			t.Errorf("%s passes now: remove it from RegressionLaunchPending (%s)", c.ID, why)
		case !pending && !ok:
			_, _, lines := RegressionRun(c)
			t.Errorf("%s (%s): wrong protected reach:\n  %s", c.ID, c.role(), strings.Join(lines, "\n  "))
		}
	}
	if len(cases) < 12 {
		t.Fatalf("only %d launcher rows: the table lost rows", len(cases))
	}
}
