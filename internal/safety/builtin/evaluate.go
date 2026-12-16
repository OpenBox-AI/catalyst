package builtin

import (
	"encoding/json"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// Input builds the check input for a tool call or a typed prompt.
func Input(tool string, input json.RawMessage, prompt, cwd, home string) check.Input {
	if tool == "" {
		return check.Input{Checkpoint: check.CheckpointAIRequest, Prompt: prompt, Cwd: cwd, Home: home}
	}
	name := tool
	if _, fn, ok := check.SplitMCP(tool); ok {
		name = fn
	}
	return check.Input{Checkpoint: check.CheckpointToolCall, Tool: tool, ToolName: name, Kind: check.KindOf(tool), Input: input, Cwd: cwd, Home: home}
}

// Modes are the values accepted by the retained settings catalogue.
var Modes = []string{"off", "monitor", "enforce"}
