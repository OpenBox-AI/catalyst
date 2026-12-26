// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package facts

import "testing"

// A shell -c body made at run time is recorded (EvaluationFailureUnresolvedBody,
// ); a later statement the walk gives up on returns a parse
// gap, and the record stays with it (s7-cdfold, owner A/B case w72).
func TestSimpleCommandsKeepTheUnresolvedBodyBesideALaterParseGap(t *testing.T) {
	for _, command := range []string{
		`bash -c "$X"; bash -O extglob -c 'echo hi'`,
		`bash -c "$X"; echo a; bash -O extglob -c 'echo hi'`,
		`bash -c "$(cat f)"; bash -O extglob -c 'echo hi'`,
	} {
		input := Input{Tool: "Bash", Command: command, CWD: "/home/alice/proj"}
		got := map[string]bool{}
		for _, simple := range SimpleCommands(input, Analyze(input)) {
			got[simple.EvaluationFailure] = true
		}
		if !got[EvaluationFailureUnresolvedBody] {
			t.Errorf("%q: the unresolved body is dropped, failures %v", command, got)
		}
	}
}
