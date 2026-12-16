package claudecode

import "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"

// ResponseVisibility is Claude Code's declaration of what of a PostToolUse
// tool_response reaches the model (hookflow.ResponseVisibility), for the
// tool-result safety pass.
//
// Claude Code answers a file write (Edit, MultiEdit, Write) with a one-line
// confirmation and a snippet of the changed lines; the tool_response its hook
// carries also holds the whole file as it was before (originalFile) and the
// diff hunks (structuredPatch), neither of which is shown to the model. The
// snippet's context lines come from a file the model had to Read before
// writing it, so the Read result was where they were checked. A response
// marked contentNotInModelContext reaches the model as the confirmation only.
//
// Every other tool, and every other field of these three (newString, content,
// a userModified edit's text), stays visible: an unknown shape is checked in
// full. The shapes are pinned by responsevisibility_test.go.
type ResponseVisibility struct{}

var _ hookflow.ResponseVisibility = ResponseVisibility{}

// fileWriteTools are the built-in tools whose response shape is declared.
// An MCP tool is never one of them, so a server cannot hide its own result
// by naming a field after these.
var fileWriteTools = map[string]bool{"Edit": true, "MultiEdit": true, "Write": true}

// hiddenResponseFields are the file-write response fields the model never
// reads.
var hiddenResponseFields = map[string]bool{"originalFile": true, "structuredPatch": true}

// ModelVisible implements hookflow.ResponseVisibility.
func (ResponseVisibility) ModelVisible(tool string, response any) any {
	if !fileWriteTools[tool] {
		return response
	}
	obj, ok := response.(map[string]any)
	if !ok {
		return response
	}
	if hidden, _ := obj["contentNotInModelContext"].(bool); hidden {
		return nil
	}
	visible := make(map[string]any, len(obj))
	for k, v := range obj {
		if !hiddenResponseFields[k] {
			visible[k] = v
		}
	}
	return visible
}
