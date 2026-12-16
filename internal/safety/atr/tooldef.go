package atr

import (
	"context"
	"strings"
)

// toolIdentityRules is TOOL_IDENTITY_RULES in tool-definition-scope.ts:
// tool_call rules whose subject is a tool's identity, kept in the
// tool-definition scope.
var toolIdentityRules = map[string]string{
	"ATR-2026-00060": "Skill impersonation: typosquatted, trust-prefixed or version-spoofed tool names, and descriptions " +
		"that claim to replace the original tool. Both are properties of a tool definition.",
}

// fieldsReadBy mirrors fieldsReadBy in tool-definition-scope.ts.
func fieldsReadBy(r *Rule) map[string]bool {
	out := map[string]bool{}
	for _, c := range r.Conditions {
		if c.Field != "" {
			out[c.Field] = true
		}
	}
	return out
}

// appliesToToolDefinition mirrors appliesToToolDefinition in
// tool-definition-scope.ts: a rule runs on a tool definition unless it is a
// tool_call rule that neither reads tool_description nor judges the tool's
// identity.
func appliesToToolDefinition(r *Rule) bool {
	if !r.SourceTypeSet || r.SourceType != "tool_call" {
		return true
	}
	if fieldsReadBy(r)["tool_description"] {
		return true
	}
	_, ok := toolIdentityRules[r.ID]
	return ok
}

// ToolDefinition is one entry of a tools/list document.
type ToolDefinition struct {
	Name        string
	Description string
	InputSchema string
}

// ScanToolDefinition evaluates one MCP tool definition under the
// tool-definition scope, the way `atr scan` evaluates a tools/list entry: an
// mcp_exchange event (untyped, so every rule's source type admits it) whose
// content is the definition and whose fields name the tool and its
// description.
func (e *Engine) ScanToolDefinition(ctx context.Context, def ToolDefinition) []Match {
	return e.evaluate(ctx, toolDefEvent(def), evalScope{toolDefinitions: true})
}

func toolDefEvent(def ToolDefinition) Event {
	content := strings.TrimSpace(def.Description + "\n" + def.InputSchema)
	fields := map[string]string{"tool_description": def.Description}
	if def.Name != "" {
		fields["tool_name"] = def.Name
	}
	if def.InputSchema != "" {
		fields["tool_args"] = def.InputSchema
	}
	return Event{Type: EventMCPExchange, Content: content, Fields: fields}
}
