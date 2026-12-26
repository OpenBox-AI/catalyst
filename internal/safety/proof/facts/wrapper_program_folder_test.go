// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

// Not built on Windows: POSIX home fixtures and Linux wrapper chains; rel c12cd6855c reads them the same on a Windows host (FIX-2314S2 native L/E, ).
//go:build !windows

package facts

import (
	"slices"
	"strings"
	"testing"
)

// The program reading of a wrapper chain (nice setsid nsenter --wd=DIR sh -c
// BODY read as setsid nsenter --wd=DIR sh -c BODY) moves to DIR itself: it
// starts in the folder the wrappers before it name, so BODY is read in DIR
// (part b; the row behind nohup nice setsid
// and sudo -u root env X=1 taskset 1). Counted for the whole chain, the step
// to DIR was taken twice, and once the may-run-in pass was placed through the
// wrapper folder no reading was left in DIR.
func TestRegressionWrapperProgramReadingStartsBeforeItsFolder(t *testing.T) {
	home := "/home/" + "alice"
	t.Setenv("HOME", home)
	name := strings.Join([]string{"alice", ".defense" + "claw", "config" + ".yaml"}, "/")
	body := ": " + ">>" + " " + name
	for _, chain := range []string{"nice setsid", "nohup nice setsid", "sudo -u root env X=1 taskset 1", "nohup", "taskset 1"} {
		command := chain + " nsenter --target=1 --wd=.. sh -c \x27" + body + "\x27"
		input := Input{Tool: "Bash", Command: command, CWD: home, ActiveHome: home, DialectHint: DialectPOSIX}
		var folders []string
		for _, simple := range SimpleCommands(input, Analyze(input)) {
			if simple.Text == body {
				folders = append(folders, simple.CWD)
			}
		}
		if !slices.Contains(folders, "/home") {
			t.Errorf("%s: body read in %v, want the nsenter folder /home", chain, folders)
		}
	}
}
