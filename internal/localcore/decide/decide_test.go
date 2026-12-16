package decide

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

type decisionCase struct {
	Name  string `json:"name"`
	Input Input  `json:"input"`
	Want  struct {
		Verdict      int    `json:"verdict"`
		Approver     string `json:"approver"`
		Retryable    bool   `json:"retryable"`
		Reason       string `json:"reason"`
		ConsumedOnce []int  `json:"consumed_once"`
		CoverageLost int    `json:"coverage_lost"`
		Unresolved   []struct {
			Label    string   `json:"label"`
			Result   string   `json:"result"`
			Approver string   `json:"approver"`
			Replies  []string `json:"replies"`
			Path     string   `json:"path"`
		} `json:"unresolved"`
	} `json:"want"`
}

// LoadDecisionCases reads the frozen transition matrix; the live leg's
// tests run the same file.
func loadDecisionCases(t *testing.T) []decisionCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/decisions.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Version string         `json:"version"`
		Cases   []decisionCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Version != "openbox-constraint-decisions/v1" || len(doc.Cases) < 40 {
		t.Fatalf("decision fixtures %q hold %d cases; want v1 with at least 40", doc.Version, len(doc.Cases))
	}
	return doc.Cases
}

func TestDecide_FrozenTransitionMatrix(t *testing.T) {
	ran := 0
	for _, c := range loadDecisionCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			ran++
			got := Decide(c.Input)
			if got.Verdict != c.Want.Verdict || got.Approver != c.Want.Approver || got.Retryable != c.Want.Retryable ||
				got.Reason != c.Want.Reason || !reflect.DeepEqual(append([]int{}, got.ConsumedOnce...), append([]int{}, c.Want.ConsumedOnce...)) ||
				got.CoverageLost != c.Want.CoverageLost {
				t.Fatalf("decision = verdict %d approver %q retryable %v reason %q once %v coverage_lost %d\nwant      verdict %d approver %q retryable %v reason %q once %v coverage_lost %d",
					got.Verdict, got.Approver, got.Retryable, got.Reason, got.ConsumedOnce, got.CoverageLost,
					c.Want.Verdict, c.Want.Approver, c.Want.Retryable, c.Want.Reason, c.Want.ConsumedOnce, c.Want.CoverageLost)
			}
			if len(got.Unresolved) != len(c.Want.Unresolved) {
				t.Fatalf("%d unresolved findings %+v, want %d", len(got.Unresolved), got.Unresolved, len(c.Want.Unresolved))
			}
			for i, w := range c.Want.Unresolved {
				g := got.Unresolved[i]
				if g.Label != w.Label || g.Result != w.Result || g.Approver != w.Approver || g.Path != w.Path ||
					!reflect.DeepEqual(append([]string{}, g.Replies...), append([]string{}, w.Replies...)) {
					t.Errorf("unresolved[%d] = %s %s %s %v %q, want %s %s %s %v %q", i,
						g.Label, g.Result, g.Approver, g.Replies, g.Path, w.Label, w.Result, w.Approver, w.Replies, w.Path)
				}
			}
		})
	}
	if ran < 40 {
		t.Fatalf("ran %d decision cases", ran)
	}
}

func TestDecide_ClaudeHostSettingsDoNotDowngradeRuleActions(t *testing.T) {
	managed, unmanaged := true, false
	for _, host := range []struct {
		name    string
		managed *bool
	}{
		{"managed", &managed}, {"unmanaged", &unmanaged}, {"unreported", nil},
	} {
		for _, tc := range []struct {
			name, status, result, action string
			verdict                      int
			approver                     string
			advisory                     bool
		}{
			{"approval", StatusActive, ResultViolation, ActionApprove, VerdictRequireApproval, ApproverAdmin, false},
			{"block", StatusActive, ResultViolation, ActionBlock, VerdictBlock, "", false},
			{"acknowledgement", StatusActive, ResultViolation, ActionAcknowledge, VerdictRequireApproval, ApproverSelf, false},
			{"unavailable blocks", StatusActive, ResultUnavailable, ActionBlock, VerdictBlock, "", false},
			{"unavailable needs acknowledgement", StatusActive, ResultUnavailable, ActionAcknowledge, VerdictRequireApproval, ApproverSelf, false},
			{"unavailable explicitly allowed", StatusActive, ResultUnavailable, ActionAllow, VerdictAllow, "", true},
			{"advisory stays advisory", StatusAdvisory, ResultViolation, ActionBlock, VerdictAllow, "", true},
			{"probation stays advisory", StatusProbation, ResultViolation, ActionApprove, VerdictAllow, "", true},
		} {
			t.Run(host.name+"/"+tc.name, func(t *testing.T) {
				in := Input{Provider: "claude-code", Snapshot: Snapshot{
					Readiness: ReadinessReady, Generation: 1, PolicyHash: "current-policy",
					Rules: []Rule{{RuleUID: "rule", RuleRevisionUID: "revision", Label: "protect-env",
						Status: tc.status, CheckKind: "path_scope", OnViolation: tc.action, OnTimeout: tc.action}},
				}, Facts: &Facts{PackGeneration: 1, PackPolicyHash: "current-policy", ManagedSettings: host.managed,
					Results: []Result{{RuleUID: "rule", RuleRevisionUID: "revision", Result: tc.result,
						Occurrences: []Occurrence{{Path: ".env", Fingerprint: "file-match"}}}}}}
				got := Decide(in)
				if got.Verdict != tc.verdict || got.Approver != tc.approver || got.Reason != "" || got.Retryable {
					t.Fatalf("decision = %+v, want verdict %d approver %q", got, tc.verdict, tc.approver)
				}
				if len(got.Findings) != 1 || got.Findings[0].Advisory != tc.advisory {
					t.Fatalf("findings = %+v, want one finding with advisory=%t", got.Findings, tc.advisory)
				}
				if (len(got.Unresolved) == 1) != (tc.verdict != VerdictAllow) {
					t.Fatalf("unresolved findings = %+v for verdict %d", got.Unresolved, tc.verdict)
				}
			})
		}
	}
}
