// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

package winquote

import "testing"

func TestPowerShellLiteralBodyAndValue(t *testing.T) {
	for _, row := range []struct{ value, body string }{
		{`C:\Users\dc-user\x.exe`, `C:\Users\dc-user\x.exe`},
		{`C:\Users\O'Brien\x.exe`, `C:\Users\O''Brien\x.exe`},
		{"C:\\Users\\O\u2019Brien\\x.exe", "C:\\Users\\O\u2019\u2019Brien\\x.exe"},
		{"\u2018a\u2019 \u201ab\u201b", "\u2018\u2018a\u2019\u2019 \u201a\u201ab\u201b\u201b"},
		{"''", "''''"},
		{"", ""},
	} {
		if got := PowerShellLiteralBody(row.value); got != row.body {
			t.Errorf("PowerShellLiteralBody(%q) = %q, want %q", row.value, got, row.body)
		}
		if got := PowerShellLiteral(row.value); got != "'"+row.body+"'" {
			t.Errorf("PowerShellLiteral(%q) = %q", row.value, got)
		}
		if got := PowerShellLiteralValue(row.body); got != row.value {
			t.Errorf("PowerShellLiteralValue(%q) = %q, want %q", row.body, got, row.value)
		}
	}
	// A lone quote is kept, as the parsers kept a lone apostrophe.
	if got := PowerShellLiteralValue("O\u2019Brien'x"); got != "O\u2019Brien'x" {
		t.Errorf("lone quotes = %q", got)
	}
}
