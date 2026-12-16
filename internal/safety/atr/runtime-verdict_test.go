package atr

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

var blockTool = []string{"block_tool", "alert"}

func TestRuntimeVerdictMatchesPanGuardPolicy(t *testing.T) {
	lookup := func(id string) *Rule {
		return map[string]*Rule{
			"medium":         {Severity: "medium", Maturity: "stable", ResponseActions: blockTool},
			"high-test":      {Severity: "high", Maturity: "test", ResponseActions: blockTool},
			"high-stable":    {Severity: "high", Maturity: "stable", ResponseActions: blockTool},
			"critical-test":  {Severity: "critical", Maturity: "test", ResponseActions: blockTool},
			"confirm":        {Severity: "critical", Maturity: "stable", Confirm: "embedding", ResponseActions: blockTool},
			"shell-syntax":   {Severity: "critical", Maturity: "stable", ScanTarget: "mcp", Subcategory: "shell-escape", ResponseActions: blockTool},
			"other-subtype":  {Severity: "critical", Maturity: "stable", ScanTarget: "mcp", Subcategory: "tool-poisoning", ResponseActions: blockTool},
			"ordinary-shell": {Severity: "critical", Maturity: "stable", Subcategory: "shell-escape", ResponseActions: blockTool},
		}[id]
	}
	for _, tc := range []struct {
		name               string
		matches            []Match
		builtin, segmented bool
		want               Verdict
	}{
		{name: "clean", want: VerdictAllow},
		{name: "medium finding", matches: []Match{{RuleID: "medium"}}, want: VerdictAllow},
		{name: "test maturity high", matches: []Match{{RuleID: "high-test"}}, want: VerdictAsk},
		{name: "stable high", matches: []Match{{RuleID: "high-stable"}}, want: VerdictDeny},
		{name: "unconfirmed embedding", matches: []Match{{RuleID: "confirm"}}, want: VerdictAsk},
		{name: "builtin shell syntax", matches: []Match{{RuleID: "shell-syntax"}}, builtin: true, want: VerdictAsk},
		{name: "MCP shell syntax", matches: []Match{{RuleID: "shell-syntax"}}, want: VerdictDeny},
		{name: "builtin with other MCP subtype", matches: []Match{{RuleID: "other-subtype"}}, builtin: true, want: VerdictDeny},
		{name: "builtin with non-MCP shell rule", matches: []Match{{RuleID: "ordinary-shell"}}, builtin: true, want: VerdictDeny},
		{name: "whole critical", matches: []Match{{RuleID: "critical-test"}}, want: VerdictDeny},
		{name: "segmented critical", matches: []Match{{RuleID: "critical-test"}}, segmented: true, want: VerdictAsk},
		{name: "segmented stable", matches: []Match{{RuleID: "high-stable"}}, segmented: true, want: VerdictDeny},
		{name: "deny outranks ask", matches: []Match{{RuleID: "high-test"}, {RuleID: "high-stable"}}, want: VerdictDeny},
		{name: "coverage record", matches: []Match{{RuleID: "high-stable", Unavailable: true}}, want: VerdictAllow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RuntimeVerdict(tc.matches, lookup, tc.builtin, tc.segmented); got != tc.want {
				t.Fatalf("verdict = %s, want %s", got, tc.want)
			}
		})
	}
}

// A rule denies only when its own response actions allow a block, on every
// surface. The ceiling never turns an ASK or an ALLOW into a DENY.
func TestRuntimeVerdictResponseActionCeiling(t *testing.T) {
	rule := func(severity, maturity string, actions ...string) *Rule {
		return &Rule{Severity: severity, Maturity: maturity, ResponseActions: actions}
	}
	rules := map[string]*Rule{
		"observe-only":    rule("critical", "stable", "alert", "snapshot", "escalate"),
		"no-actions":      rule("critical", "stable"),
		"review-only":     rule("critical", "stable", "require_human_review", "quarantine_artifact", "reduce_permissions"),
		"block-tool":      rule("critical", "test", "block_tool"),
		"block-input":     rule("critical", "test", "alert", "block_input"),
		"block-output":    rule("high", "stable", "block_output"),
		"kill-agent":      rule("critical", "test", "kill_agent"),
		"quarantine":      rule("critical", "test", "quarantine_session"),
		"reset-context":   rule("critical", "test", "reset_context"),
		"blocking-medium": rule("medium", "stable", "block_tool"),
		"blocking-high":   rule("high", "test", "block_tool"),
	}
	for _, tc := range []struct {
		rule string
		want Verdict
	}{
		{"observe-only", VerdictAsk},
		{"no-actions", VerdictAsk},
		{"review-only", VerdictAsk},
		{"block-tool", VerdictDeny},
		{"block-input", VerdictDeny},
		{"block-output", VerdictDeny},
		{"kill-agent", VerdictDeny},
		{"quarantine", VerdictDeny},
		{"reset-context", VerdictDeny},
		{"blocking-medium", VerdictAllow},
		{"blocking-high", VerdictAsk},
	} {
		for _, builtin := range []bool{true, false} {
			if got := RuntimeVerdict([]Match{{RuleID: tc.rule}}, func(id string) *Rule { return rules[id] }, builtin, false); got != tc.want {
				t.Errorf("%s (builtin %t) = %s, want %s", tc.rule, builtin, got, tc.want)
			}
		}
	}
	if got := RuntimeVerdict([]Match{{RuleID: "observe-only"}, {RuleID: "block-input"}}, func(id string) *Rule { return rules[id] }, false, false); got != VerdictDeny {
		t.Fatalf("a block-eligible match beside a demoted one = %s, want DENY", got)
	}
}

func TestCorpusLoadsResponseActions(t *testing.T) {
	corpus, err := LoadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string][]string{
		"ATR-2026-00040": {"escalate", "alert", "snapshot"},
		"ATR-2026-00129": {"alert", "block_input"},
		"ATR-2026-00150": {"block_tool", "alert"},
	} {
		rule := corpus.Rule(id)
		if rule == nil {
			t.Fatalf("%s is missing from the runtime corpus", id)
		}
		if !slices.Equal(rule.ResponseActions, want) {
			t.Errorf("%s response actions = %v, want %v", id, rule.ResponseActions, want)
		}
	}
	for _, rule := range corpus.Rules {
		if len(rule.ResponseActions) == 0 {
			t.Errorf("%s has no response actions; the guard list below would not show it", rule.ID)
		}
	}
}

// ceilingGuard lists the critical and high runtime rules the response-action
// ceiling turns from DENY into ASK. A corpus update that changes a rule's
// ceiling shows up here as a reviewable diff.
const ceilingGuard = "testdata/runtime-ceiling-" + RuntimeTag + ".txt"

func TestRuntimeCeilingDemotedRules(t *testing.T) {
	corpus, err := LoadRuntime()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, rule := range corpus.Rules {
		if (rule.Severity == "critical" || rule.Severity == "high") && !rule.BlockEligible() {
			got = append(got, fmt.Sprintf("%s %s %s", rule.SourceType, rule.ID, rule.Severity))
		}
	}
	slices.Sort(got)
	raw, err := os.ReadFile(ceilingGuard)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			want = append(want, line)
		}
	}
	for _, line := range got {
		if !slices.Contains(want, line) {
			t.Errorf("newly demoted: %s", line)
		}
	}
	for _, line := range want {
		if !slices.Contains(got, line) {
			t.Errorf("no longer demoted: %s", line)
		}
	}
	if len(got) != 148 {
		t.Errorf("%d critical or high rules lack a blocking response action, want 148 in %s", len(got), RuntimeTag)
	}
}

func TestRuntimeVerdictLoadsBundledConfirmationMetadata(t *testing.T) {
	corpus, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	const id = "ATR-2026-00001"
	if rule := corpus.Rule(id); rule == nil || rule.Confirm != "embedding" {
		t.Fatalf("bundled rule %s lost its confirmation metadata", id)
	}
	if got := RuntimeVerdict([]Match{{RuleID: id}}, corpus.Rule, false, false); got != VerdictAsk {
		t.Fatalf("verdict = %s, want ASK", got)
	}
}
