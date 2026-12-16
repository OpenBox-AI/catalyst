package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func TestTodayFindingTitlesUsePrivacyMetadataAndKeepRetiredRuleIDs(t *testing.T) {
	for _, tc := range []struct{ rule, title string }{
		{"secret_in_tool_call/unscanned", "Input too large to scan for secrets"},
		{"secret_in_tool_call/github_token", "Secret in tool call"},
		{"personal_data/email", "Personal data: email"},
		{"packages_malicious/unparsed", ""},
		{"removed/check", ""},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			record := store.Record{TS: time.Now(), Safety: map[string]any{
				"rule_id": tc.rule, "outcome": "blocked", "category": "skill-compromise", "finding_id": "finding-original",
			}}
			finding := findingOf(record)
			if finding.Title != tc.title || finding.RuleID != tc.rule || finding.Outcome != "blocked" || finding.FindingID != "finding-original" {
				t.Fatalf("finding = %+v", finding)
			}
			if finding.Command != "" {
				t.Fatal("readable title must not introduce command capture")
			}
		})
	}
}

func TestReviewFindingTitlesKeepPrivacyAndRetiredRulesDistinct(t *testing.T) {
	home := todayHome(t)
	for _, rule := range []string{"secret_in_tool_call/unscanned", "packages_malicious/unparsed", "removed/check"} {
		todaySeed(t, home, todaySeedFinding{ref: "session", rule: rule, category: "skill-compromise", severity: "high", outcome: "blocked", tool: "Bash", at: todayNow.Add(-time.Hour)})
	}
	code, out, errOut := reviewRun(t, home, "--json")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var view reviewView
	if err := json.Unmarshal([]byte(out), &view); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"secret_in_tool_call/unscanned": "Input too large to scan for secrets", "packages_malicious/unparsed": "", "removed/check": ""}
	if len(view.Rules) != len(want) {
		t.Fatalf("got %d rules, want %d", len(view.Rules), len(want))
	}
	for _, rule := range view.Rules {
		if title, ok := want[rule.Rule]; !ok || rule.Title != title || rule.Blocked != 1 {
			t.Fatalf("unexpected rule: %+v", rule)
		}
	}
}
