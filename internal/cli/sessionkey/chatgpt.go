package sessionkey

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"regexp"
	"strings"
)

const ChatSurfaceGPT = "chatgpt"
const gptPrefix = chatKeyPrefix + ChatSurfaceGPT + ":"

var chatUUID = regexp.MustCompile("^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$")

// IsChatGPTTurn excludes Codex responses, conversation history and sibling hosts.
func IsChatGPTTurn(host, path string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return asciiLower(host) == "chatgpt.com" && (path == "/backend-api/conversation" || path == "/backend-api/f/conversation")
}

// Keep only the final message identity. Requests have already passed the
// gateway size limit, but history can contain many messages or attachments.
type lastChatMessage struct {
	ID     string
	Author struct{ Role string }
}
type chatHistory struct{ last lastChatMessage }

func (h *chatHistory) UnmarshalJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('[') {
		return errors.New("expected chat messages")
	}
	h.last = lastChatMessage{}
	for d.More() {
		var m lastChatMessage
		if err := d.Decode(&m); err != nil {
			return err
		}
		h.last = m
	}
	_, err := d.Token()
	return err
}

// ResolveBrowserTurn uses only bounded identifiers. For a first message the
// server may not have assigned a conversation yet. Never group unrelated
// first messages under a shared empty session.
func ResolveBrowserTurn(host, path, body string) (string, bool) {
	if IsClaudeAction(host, path) {
		id, _, ok := ClaudeAction(body)
		if !ok {
			return "", false
		}
		return claudePrefix + id, true
	}
	if !IsChatGPTTurn(host, path) {
		return ResolveChat(host, path)
	}
	var req struct {
		Action       string
		Conversation string `json:"conversation_id"`
		Messages     chatHistory
	}
	if json.Unmarshal([]byte(body), &req) != nil {
		return "", false
	}
	switch req.Action {
	case "next":
		if req.Messages.last.Author.Role != "user" {
			return "", false
		}
	case "continue", "variant":
	default:
		return "", false
	}
	if chatUUID.MatchString(req.Conversation) {
		return gptPrefix + req.Conversation, true
	}
	if req.Action == "next" && req.Conversation == "" {
		if id := req.Messages.last.ID; chatUUID.MatchString(id) {
			return gptPrefix + "message:" + id, true
		}
	}
	return "", false
}

// ChatProvider selects the same owner for privacy, identity and delivery.
func ChatProvider(key string) Provider {
	if strings.HasPrefix(key, gptPrefix) {
		return Codex
	}
	return ClaudeCode
}

// CompletedChatKey joins an initial request to later turns when the server
// returns its assigned conversation ID. Never take an ID from message text.
func CompletedChatKey(key, response string) string {
	if !strings.HasPrefix(key, gptPrefix+"message:") {
		return key
	}
	for line := range strings.SplitSeq(response, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var event struct {
			Conversation string `json:"conversation_id"`
		}
		if json.Unmarshal([]byte(line), &event) == nil && chatUUID.MatchString(event.Conversation) {
			return gptPrefix + event.Conversation
		}
	}
	return key
}

// BrowserKey checks the preliminary key against the actual upstream host.
// The incoming Host header must never assign an unrelated destination.
func BrowserKey(host, path, body, key string) (string, bool) {
	if IsClaudeAction(host, path) && strings.HasPrefix(key, claudePrefix) && chatUUID.MatchString(strings.TrimPrefix(key, claudePrefix)) {
		return key, true
	}
	if IsChatGPTTurn(host, path) && strings.HasPrefix(key, gptPrefix) {
		return key, true
	}
	return ResolveBrowserTurn(host, path, body)
}
