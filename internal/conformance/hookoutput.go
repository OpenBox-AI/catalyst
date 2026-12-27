package conformance

import (
	"encoding/json"
	"slices"
	"strings"
)

// ContextOnlyToolAllow checks the Claude Code and Codex response that gives
// the agent an ALLOW explanation without granting native tool permission.
func ContextOnlyToolAllow(out string) bool {
	var response map[string]map[string]string
	if json.Unmarshal([]byte(out), &response) != nil || len(response) != 1 {
		return false
	}
	hook := response["hookSpecificOutput"]
	reason, ok := strings.CutPrefix(hook["additionalContext"], "ALLOW — ")
	return len(hook) == 2 && hook["hookEventName"] == "PreToolUse" && ok && strings.TrimSpace(reason) != ""
}

// ToolDenialRequiresRevision checks that a local rule rejection goes back to
// the current agent without rewriting the action or granting native permission.
func ToolDenialRequiresRevision(out string, rules ...string) bool {
	return ToolDenial(out, append(slices.Clone(rules), "Revise the proposed action")...) ||
		ToolDenial(out, append(slices.Clone(rules), "Do this instead: ")...)
}

// ToolDenialAsksDeveloper checks the native refusal that holds the action
// until the developer answers in the chat, which is the default for an action
// a rule holds.
func ToolDenialAsksDeveloper(out string, rules ...string) bool {
	return ToolDenial(out, append(rules, "Catalyst held this action until the developer answers in chat")...)
}

// ToolDenial checks the native refusal and its stated reasons.
func ToolDenial(out string, reasons ...string) bool {
	var wire struct {
		Hook struct {
			Name     string          `json:"hookEventName"`
			Decision string          `json:"permissionDecision"`
			Reason   string          `json:"permissionDecisionReason"`
			Input    json.RawMessage `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}
	if json.Unmarshal([]byte(out), &wire) != nil {
		return false
	}
	h := wire.Hook
	if h.Name != "PreToolUse" || h.Decision != "deny" || len(h.Input) != 0 || !strings.HasPrefix(h.Reason, "DENY — ") {
		return false
	}
	for _, r := range reasons {
		if !strings.Contains(h.Reason, r) {
			return false
		}
	}
	return true
}

// ToolAllow checks a PreToolUse response that lets the call proceed without
// granting native tool permission: either no response, when OpenBox has
// nothing to tell the agent, or a context-only ALLOW explanation.
func ToolAllow(out string) bool {
	return strings.TrimSpace(out) == "" || ContextOnlyToolAllow(out)
}
