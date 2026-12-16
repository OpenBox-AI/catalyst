package claudecode

import (
	"encoding/json"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
)

// reasoningLine is the part of a Claude Code transcript line the goal judge
// reads: who wrote it and, for an assistant message, its text blocks.
type reasoningLine struct {
	Type      string `json:"type"`
	Sidechain bool   `json:"isSidechain"`
	Message   struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// reasoningBefore is what the main agent wrote just before the call in
// flight: the assistant text after the last user line (a prompt or a tool
// result) of the transcript at path, in order. A subagent's call has its own
// transcript and its reasoning is not read from the parent's, so a call that
// carries an agent id has none. Anything unreadable is no reasoning.
func reasoningBefore(path string, ev *HookEvent) string {
	if path == "" || ev.AgentID != "" || ev.AgentType != "" {
		return ""
	}
	lines := hookflow.ReadTranscriptTail(path)
	var parts []string
	for i := len(lines) - 1; i >= 0; i-- {
		var l reasoningLine
		if strings.TrimSpace(lines[i]) == "" || json.Unmarshal([]byte(lines[i]), &l) != nil || l.Sidechain {
			continue
		}
		if l.Type == "user" {
			break
		}
		if l.Type != "assistant" {
			continue
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(l.Message.Content, &blocks) != nil {
			continue
		}
		var texts []string
		for _, b := range blocks {
			if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
				texts = append(texts, strings.TrimSpace(b.Text))
			}
		}
		if len(texts) > 0 {
			parts = append([]string{strings.Join(texts, "\n\n")}, parts...)
		}
	}
	return strings.Join(parts, "\n\n")
}
