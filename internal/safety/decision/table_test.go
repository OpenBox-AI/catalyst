package decision

import (
	"strings"
	"testing"
)

func TestCells(t *testing.T) {
	// Keep the expected columns independent of the embedded table. Exercise
	// selection with all rows present, including every more specific override.
	cases := []struct {
		id, source, class, lane, certainty string
		final                              bool
		enforce, monitor, off              Action
	}{
		{"invalid", "evaluation_failed", "invalid", "", "", false, Deny, Deny, Deny},
		{"self-protection", "self", "", "", "", false, Deny, Warn, Allow},
		{"organization", "organization", "", "", "", false, Deny, Warn, Allow},
		{"gate-unavailable", "evaluation_failed", "gate", "", "", false, Deny, Warn, Deny},
		{"policy-unavailable", "evaluation_failed", "policy", "", "", false, Deny, Deny, Deny},
		{"atr-unavailable", "evaluation_failed", "atr", "", "", false, Deny, Warn, Allow},
		{"proof-unavailable", "evaluation_failed", "proof", "", "", true, Deny, Warn, Allow},
		{"incomplete-review", "evaluation_failed", "review", "catalyst", "", true, Deny, Warn, Allow},
		{"incomplete-scan", "evaluation_failed", "coverage", "", "", false, Allow, Warn, Allow},
		{"partial-match", "atr", "blocking", "catalyst", "", true, Deny, Warn, Allow},
		{"hook-review", "atr", "blocking", "catalyst", "", false, Hold, Warn, Allow},
		{"block-match", "atr", "blocking", "mcp", "", false, Deny, Warn, Allow},
		{"transfer", "transfer", "", "", "", false, Hold, Warn, Allow},
		{"shell-syntax", "atr", "syntax", "catalyst", "", false, AskJev, AskJev, Allow},
		{"hook-uncertain", "atr", "uncertain", "catalyst", "", false, AskJev, AskJev, Allow},
		{"ask-checker", "atr", "uncertain", "hook", "", false, AskJev, Warn, Allow},
		{"checker-allowed", "checker", "cleared", "", "", false, Allow, Warn, Allow},
		{"checker-denied", "checker", "flagged", "", "", false, Deny, Warn, Allow},
		{"checker-failed", "evaluation_failed", "checker", "", "", false, Deny, Warn, Allow},
		{"atr-observed", "atr", "observed", "", "", false, RecordOnly, RecordOnly, Allow},
		{"private-evidence", "privacy", "", "", "", false, RecordOnly, RecordOnly, RecordOnly},
		{"result-inferred", "result", "secret", "", "maybe", false, RecordOnly, RecordOnly, Allow},
		{"result-secret", "result", "secret", "", "known", false, Deny, Warn, Allow},
		{"result-threat", "result", "threat", "", "", false, Deny, Warn, Allow},
		{"result-gap", "evaluation_failed", "result", "", "", false, RecordOnly, RecordOnly, Allow},
		{"browser-advisory", "browser", "", "", "", false, RecordOnly, RecordOnly, RecordOnly},
		{"proxy-disabled", "proxy", "disabled", "", "", false, Allow, Allow, Allow},
		{"proxy-interrupted", "evaluation_failed", "inspection", "", "", false, RecordOnly, RecordOnly, Allow},
		{"proxy-secret", "proxy", "secret", "", "", false, Hold, RecordOnly, Allow},
		{"proxy-watched", "proxy", "watched", "", "", false, RecordOnly, RecordOnly, RecordOnly},
		{"scanner-finding", "scanner", "finding", "", "", false, RecordOnly, RecordOnly, RecordOnly},
		{"scanner-unavailable", "scanner", "unavailable", "", "", false, RecordOnly, RecordOnly, RecordOnly},
		{"clean", "clean", "", "", "", false, Allow, Allow, Allow},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			for mode, want := range map[string]Action{"enforce": tc.enforce, "monitor": tc.monitor, "off": tc.off} {
				in := Input{Lane: tc.lane, Modes: map[string]Mode{"check": {Mode: mode}}, Findings: []Finding{{Source: tc.source, Class: tc.class, Check: "check", Certainty: tc.certainty, Final: tc.final}}}
				if got := Evaluate(in); got.Action != want || got.RowID != tc.id || got.Index != 0 {
					t.Errorf("%s got %+v, want %s under %s", mode, got, want, tc.id)
				}
			}
		})
	}
}

func TestIndependentModesAndPrecedence(t *testing.T) {
	in := Input{Lane: "catalyst", Modes: map[string]Mode{"threat": {Mode: "off"}, "policy": {Mode: "enforce"}}, Findings: []Finding{{Source: "atr", Class: "blocking", Check: "threat"}, {Source: "organization", Check: "policy"}}}
	if v := Evaluate(in); v.Action != Deny || v.RowID != "organization" {
		t.Fatal(v)
	}
	in.Findings = append(in.Findings, Finding{Source: "self", Check: "policy"})
	if v := Evaluate(in); v.RowID != "self-protection" || v.Index != 2 {
		t.Fatal(v)
	}
	in.Findings = []Finding{{Source: "missing"}}
	if v := Evaluate(in); v.Action != Deny || v.RowID != "invalid" {
		t.Fatal(v)
	}
	in.Findings = nil
	if v := Evaluate(in); v.Action != Allow || v.Index != -1 || v.RowID != "clean" {
		t.Fatal(v)
	}
}

func TestStrictRowParsingAndProofSelectors(t *testing.T) {
	const good = "- {id: edge, source: proof, class: write, deployment: managed, tier: strict, certainty: known, severity: high, reach: fs, final: false, enforce: hold, monitor: warn, off: allow}\n"
	for _, bad := range []string{"", good + good, good + "---\n" + good, strings.Replace(good, "hold", "permit", 1), strings.Replace(good, "severity", "severty", 1), strings.Replace(good, ", off: allow", "", 1),
		strings.Replace(good, "off: allow", "off: allow, inconclusive: hold", 1), strings.Replace(good, "off: allow", "off: allow, no_review: stop", 1)} {
		if _, err := LoadRows([]byte(bad)); err == nil {
			t.Errorf("accepted invalid table %q", bad)
		}
	}
	table, err := LoadRows([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	in := Input{Deployment: "managed", Tier: "strict", Findings: []Finding{{Source: "proof", Class: "write", Certainty: "known", Severity: "high", Reach: "fs"}}}
	if v := EvaluateRows(table, in); v.Action != Hold {
		t.Fatal(v)
	}
	in.Findings[0].Final = true
	if v := EvaluateRows(table, in); v.Action != Deny {
		t.Fatal(v)
	}
}
