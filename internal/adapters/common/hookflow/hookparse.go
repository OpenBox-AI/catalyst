package hookflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// MaxHookPayload bounds what a hook reads from its stdin: 32 MiB.
const MaxHookPayload = 32 << 20

// ParseHookEvent decodes one hook's stdin JSON into an adapter's HookEvent,
// through a size-bounded reader (MaxHookPayload).
func ParseHookEvent[E any](r io.Reader) (*E, error) {
	dec := json.NewDecoder(io.LimitReader(r, MaxHookPayload))
	var ev E
	if err := dec.Decode(&ev); err != nil {
		if err == io.EOF {
			return nil, fmt.Errorf("empty hook payload")
		}
		return nil, fmt.Errorf("parse hook payload: %w", err)
	}
	return &ev, nil
}

// ParseHookName validates a hook name against an adapter's known set; tool is
// the provider's display name ("Claude Code", "Codex", "Muse").
func ParseHookName[H ~string](s string, known map[H]bool, tool string) (H, error) {
	h := H(s)
	if !known[h] {
		return "", fmt.Errorf("unknown %s hook %q", tool, s)
	}
	return h, nil
}

// MonitorAsBash is a tool call with Claude Code's Monitor tool, which runs its
// command as Bash runs one in the background, read as that Bash call. Whatever
// reads a recorded payload itself needs it too. Any other call, and a Monitor
// call that only opens a WebSocket, stays as it is.
func MonitorAsBash(tool string, input json.RawMessage) (string, json.RawMessage) {
	if tool != "Monitor" {
		return tool, input
	}
	var in map[string]json.RawMessage
	if json.Unmarshal(input, &in) != nil {
		return tool, input
	}
	if command := string(in["command"]); command == "" || command == "null" || command == `""` {
		return tool, input
	}
	if !unambiguousToolInput(input) {
		return "Bash", input // a repeated key stays visible to the checks
	}
	delete(in, "timeout_ms")
	delete(in, "persistent")
	in["run_in_background"] = json.RawMessage("true")
	// Some checks match the raw text, so "&", "<" and ">" stay as Bash sends them.
	var call bytes.Buffer
	enc := json.NewEncoder(&call)
	enc.SetEscapeHTML(false)
	if enc.Encode(in) != nil {
		return "Bash", input
	}
	return "Bash", bytes.TrimSpace(call.Bytes())
}
