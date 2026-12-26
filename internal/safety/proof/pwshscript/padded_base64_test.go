// Copyright 2026 Cisco Systems, Inc. and its affiliates
//
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package pwshscript

import (
	"testing"
)

// RegressionPaddedRows are -EncodedCommand words with spaces before, after or
// inside the base64 text. .NET Convert.FromBase64String skips them, so the host
// runs the script and each is a Static table shape whose text is the decoded
// script. A tab, CR or LF in the word is skipped by the
// host too (Regression_encoded_blanks_test.go).
func RegressionPaddedRows(script string) [][]string {
	enc := r6enc(script)
	return [][]string{
		{"-ec", " " + enc + " "},
		{"-EncodedCommand", "  " + enc},
		{"-enc", enc + " "},
		{"-e", enc[:4] + " " + enc[4:]},
		{"-nop", "-ec", enc[:8] + "  " + enc[8:] + " "},
	}
}

func TestRegressionPaddedEncodedCommandWordIsRead(t *testing.T) {
	const script = "Remove-Item -Recurse -Force $HOME\\.catalyst"
	for _, argv := range RegressionPaddedRows(script) {
		for _, host := range []string{"pwsh", "powershell", "PowerShell.EXE"} {
			for _, d := range []Dialect{DialectUnknown, DialectWindowsPS51, DialectPwsh7} {
				ns, ok := firstHostNested(hostShapeSource(host, argv), d)
				if !ok || !ns.Static || ns.Text != script {
					t.Errorf("host=%s d=%d argv=%q: want Static %q, got ok=%v %+v", host, d, argv, script, ok, ns)
				}
			}
		}
	}
	if dec, ok := DecodeEncodedCommand("\n " + r6enc("a b") + "\t "); !ok || dec != "a b" {
		t.Errorf("DecodeEncodedCommand padded: %q %v", dec, ok)
	}
}

// Blanks the host does not skip keep the word outside the table: the host
// rejects it and runs nothing.
func TestRegressionOtherBlanksStayUnread(t *testing.T) {
	enc := r6enc("Write-Output a")
	for _, w := range []string{"\f" + enc, enc + "\v", "\u00a0" + enc} {
		ns, ok := firstHostNested(hostShapeSource("pwsh", []string{"-ec", w}), DialectPwsh7)
		if !ok || ns.Static || ns.Reason != ReasonNonLiteral {
			t.Errorf("%q: want NotStatic %s, got ok=%v %+v", w, ReasonNonLiteral, ok, ns)
		}
	}
}

// TestRegressionHostRunsPaddedEncodedCommand is the host oracle: Windows
// PowerShell 5.1 (on Windows) and pwsh (PSPARSE_ORACLE or on PATH) run a padded
// -EncodedCommand word, so leaving it unread hides a script that runs.
