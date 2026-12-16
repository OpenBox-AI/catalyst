package hookflow

import (
	"context"
	"encoding/json"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

// EvaluateATRExample uses the native hook's input mapping and deterministic
// evaluation. Examples have no session, policy override, checker, or findings sink.
func EvaluateATRExample(ctx context.Context, tool string, input json.RawMessage, prompt string) RuntimeATRDecision {
	in := RuntimeATRInput{Checkpoint: atr.CheckpointAIRequest, Content: prompt}
	if tool != "" {
		in.Checkpoint = atr.CheckpointToolCall
		in.Tool = tool
		surface := atrToolCall("", "", "", tool, input)
		in.scanTool, in.Content, in.BuiltinSurface, in.segments = surface.scanTool, surface.content, surface.builtin, surface.segments
	}
	return EvaluateATRSecurity(ctx, in)
}
