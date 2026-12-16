package claudecode

import (
	"context"
	"encoding/json"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
)

// LocalRewrite is the PreToolUse local rewrite for one call, as the hook
// makes it on the proceed path: the adapter's decision request, the local
// redactor, then hookflow.ApplyInputRedaction over the adapter's content
// fields. It returns the updatedInput the hook would emit, or nil when the
// call proceeds with the agent's own bytes. Secret detection is taken as on
// (its default).
func LocalRewrite(toolName string, toolInput json.RawMessage) json.RawMessage {
	ev := &HookEvent{HookEventName: "PreToolUse", ToolName: toolName, ToolInput: toolInput}
	dec := hookflow.NewDecider().Decide(context.Background(), buildDecisionRequest(Identity{}, ev, true))
	return hookflow.ApplyInputRedaction(dec, true, toolInput, contentFieldKeys)
}
