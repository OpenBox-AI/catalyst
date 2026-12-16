package atr

// Adapted from PanGuard panguard-mcp-proxy and panguard-guard, commit 83b16f80.
// Copyright (c) 2025-2026 Panguard AI Team. See third_party/panguard/LICENSE.

import "slices"

// Verdict is the deterministic result before any agent adjudication.
type Verdict string

const (
	VerdictAllow Verdict = "ALLOW"
	VerdictAsk   Verdict = "ASK"
	VerdictDeny  Verdict = "DENY"
)

// blockingResponseActions are the response actions PanGuard's guard daemon
// turns into a block (ATR_ACTION_MAP in panguard-guard's analyze-agent.ts at
// 83b16f80). A rule whose response.actions name none of them only alerts.
var blockingResponseActions = []string{"block_tool", "block_input", "block_output", "kill_agent", "quarantine_session", "reset_context"}

// RuntimeVerdict applies the severity and maturity policy of PanGuard's
// ProxyEvaluator (shouldHardDeny at 83b16f80) under the response-action
// ceiling PanGuard's guard daemon reads (pickATRAction): a match denies only
// when its rule's own response.actions include a blocking action. The
// ceiling applies on every surface, builtin and MCP alike, and only ever
// turns a DENY into an ASK. The caller handles incomplete evaluation and any
// independent policy, such as an organization block list. Unavailable
// evaluations are coverage records, not rule matches.
//
// Rules scoped to MCP shell syntax are less conclusive on a coding agent's
// shell. A segmented input additionally requires stable maturity to deny.
func RuntimeVerdict(matches []Match, lookup func(string) *Rule, builtinToolSurface, segmented bool) Verdict {
	verdict := VerdictAllow
	for _, match := range matches {
		if match.Unavailable {
			continue
		}
		rule := lookup(match.RuleID)
		if rule == nil || (rule.Severity != "critical" && rule.Severity != "high") {
			continue
		}
		if (!segmented || rule.Maturity == "stable") && rule.BlockEligible() && panguardHardDeny(rule, builtinToolSurface) {
			return VerdictDeny
		}
		verdict = VerdictAsk
	}
	return verdict
}

// BlockEligible reports whether the rule's response.actions allow a block.
// A rule with no response.actions does not.
func (r *Rule) BlockEligible() bool {
	return slices.ContainsFunc(r.ResponseActions, func(action string) bool {
		return slices.Contains(blockingResponseActions, action)
	})
}

// ShellInconclusive reports a rule written for MCP tool arguments whose
// shell or injection syntax is ordinary in a coding agent's own tools, so a
// match there is not conclusive.
func (r *Rule) ShellInconclusive(builtinToolSurface bool) bool {
	if !builtinToolSurface || r.ScanTarget != "mcp" {
		return false
	}
	switch r.Subcategory {
	case "shell-escape", "parameter-injection", "command-injection":
		return true
	}
	return false
}

func panguardHardDeny(rule *Rule, builtinToolSurface bool) bool {
	if rule.Confirm == "embedding" || rule.ShellInconclusive(builtinToolSurface) {
		return false
	}
	return rule.Severity == "critical" || (rule.Severity == "high" && rule.Maturity == "stable")
}
