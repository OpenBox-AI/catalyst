package timeline

import (
	"encoding/json"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// maxAdvisoryChecks bounds how many considered checks of one Catalyst record
// are read.
const maxAdvisoryChecks = 64

// CatalystRowNotices projects the considered rows of a Catalyst tool pass.
// Only closed check categories enter the gap explanation.
func CatalystRowNotices(r trace.Record) (findings []Finding, gapReason string) {
	findings, gapReason, _ = catalystRowReasons(r)
	return findings, gapReason
}

func catalystRowReasons(r trace.Record) (findings []Finding, gapReason, blockReason string) {
	if r.Stage != trace.StagePerCall || r.Outcome != "catalyst" || r.Activity == nil ||
		r.Activity.Source != "hook" || r.Activity.Kind != "tool" {
		return nil, "", ""
	}
	raw, err := json.Marshal(r.Detail["considered"])
	if err != nil {
		return nil, "", ""
	}
	var checks []struct {
		RuleUID   string `json:"rule_uid"`
		Label     string `json:"label"`
		Source    string `json:"source"`
		Method    string `json:"method"`
		Result    string `json:"result"`
		Reason    string `json:"reason"`
		Kind      string `json:"kind"`
		Quiet     bool   `json:"quiet"`
		Probation bool   `json:"probation"`
	}
	if json.Unmarshal(raw, &checks) != nil {
		return nil, "", ""
	}

	for i, c := range checks {
		if i == maxAdvisoryChecks {
			break
		}

		// A private refusal can still identify a built-in policy. Use only the
		// structural check identity and verdict, never its free-form reason.
		if blockReason == "" && r.Detail["verdict"] == "DENY" && c.Source == "security" && c.Method == "protection" && c.Result == "breaks" {
			blockReason = constraints.SelfProtectionSummary(c.RuleUID)
		}

		category := ""
		switch c.Source {
		case "security":
			category = "security"
		case "goal":
			category = "goal"
		case "session":
			category = "constraint"
		case "repo", "personal":
			category = "rule"
		default:
			continue
		}
		switch RowKind(c.Result, c.Quiet, c.Probation, c.Kind) {
		case "gap":
			if gapReason == "" {
				switch category {
				case "security":
					gapReason = "Security check could not decide"
				case "goal":
					gapReason = "Goal check could not decide"
				case "constraint":
					gapReason = "Session rule check could not decide"
				case "rule":
					gapReason = "Rule check could not decide"
				}
			}
			continue
		case "finding":
			// Quiet security assessments stay in the per-call evidence. The
			// hook did not issue an agent warning for this finding.
			if c.Quiet && category == "security" {
				continue
			}
		default:
			continue
		}
		f := Finding{Category: category}
		if category != "goal" {
			f.RuleID = advisoryRuleName(c.Label, c.Reason, c.RuleUID)
		}
		findings = uniqueValue(findings, f)
	}
	return findings, gapReason, blockReason
}

// advisoryRuleName is the rule's label when the check carries it, or its
// recorded reason starts with it ("plan: ..."), else its id; "" when none is
// a plain label.
func advisoryRuleName(label, reason, uid string) string {
	if labelPattern.MatchString(label) {
		return label
	}
	if prefix, _, ok := strings.Cut(reason, ": "); ok && labelPattern.MatchString(prefix) {
		return prefix
	}
	if labelPattern.MatchString(uid) {
		return uid
	}
	return ""
}

// RowKind classifies a considered check, preserving ambiguous historical
// advisories as findings and decided probation findings in history.
func RowKind(result string, quiet, probation bool, kind string) string {
	if kind != "" {
		return kind
	}
	if result != "advisory" {
		return "pass"
	}
	if quiet && !probation {
		return "gap"
	}
	return "finding"
}
