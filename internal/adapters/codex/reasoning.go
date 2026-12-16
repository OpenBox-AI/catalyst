package codex

import (
	"encoding/json"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
)

// reasoningBefore is what the main agent wrote just before the call in
// flight: the assistant message text after the last user message or tool
// output of the rollout at path, in order. A subagent's call is not read
// from the parent's rollout, so a call that carries an agent id has none.
// Anything unreadable is no reasoning.
func reasoningBefore(path string, ev *HookEvent) string {
	if path == "" || ev.AgentID != "" || ev.AgentType != "" {
		return ""
	}
	lines := hookflow.ReadTranscriptTail(path)
	var parts []string
	for i := len(lines) - 1; i >= 0; i-- {
		var l struct {
			Type    string `json:"type"`
			Payload struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"payload"`
		}
		if strings.TrimSpace(lines[i]) == "" || json.Unmarshal([]byte(lines[i]), &l) != nil || l.Type != "response_item" {
			continue
		}
		switch l.Payload.Type {
		case "function_call_output", "custom_tool_call_output":
			return strings.Join(parts, "\n\n")
		case "message":
			if l.Payload.Role == "user" {
				return strings.Join(parts, "\n\n")
			}
			var texts []string
			for _, c := range l.Payload.Content {
				if c.Type == "output_text" && strings.TrimSpace(c.Text) != "" {
					texts = append(texts, strings.TrimSpace(c.Text))
				}
			}
			if len(texts) > 0 {
				parts = append([]string{strings.Join(texts, "\n\n")}, parts...)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}
