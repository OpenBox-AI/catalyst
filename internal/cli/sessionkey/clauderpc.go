package sessionkey

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"io"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
)

const (
	claudePrefix = chatKeyPrefix + ChatSurfaceClaudeAI + ":"
	service      = "/claudeai-rpc/anthropic.bard.api.v1alpha.ConversationService/"
	maxTimeline  = 8 << 20
)

func IsClaudeAction(host, path string) bool {
	return IsClaudeAIHost(host) && path == service+"PerformAction"
}
func IsClaudeRPC(host, path string) bool {
	return IsClaudeAction(host, path) || IsClaudeAIHost(host) && path == service+"StreamTimeline"
}

// field reads only singular length-delimited fields on known message paths.
// Reject duplicates, truncated messages and group encodings.
func field(b []byte, path ...protowire.Number) []byte {
	for _, want := range path {
		var found []byte
		for len(b) > 0 {
			n, t, k := protowire.ConsumeTag(b)
			if k < 0 || t == protowire.StartGroupType {
				return nil
			}
			b = b[k:]
			if n == want {
				if t != protowire.BytesType || found != nil {
					return nil
				}
				found, k = protowire.ConsumeBytes(b)
			} else {
				k = protowire.ConsumeFieldValue(n, t, b)
			}
			if k < 0 {
				return nil
			}
			b = b[k:]
		}
		b = found
	}
	return b
}

func ClaudeAction(body string) (conversationID, prompt string, ok bool) {
	id, _, prompt, ok := ClaudeTurn(body)
	return id, prompt, ok
}

// ClaudeTurn reads the action's conversation and expected assistant UUIDs.
// Preferences, tool definitions and attachments never enter the prompt.
func ClaudeTurn(body string) (id, assistant, prompt string, ok bool) {
	b := []byte(body)
	id = string(field(b, 1, 2))
	action := field(b, 2)
	user := field(action, 1)
	assistant = string(field(action, 2))
	text := field(action, 3)
	if !chatUUID.MatchString(id) || !chatUUID.Match(user) || !chatUUID.MatchString(assistant) || string(user) == assistant || !utf8.Valid(text) || len(bytes.TrimSpace(text)) == 0 {
		return "", "", "", false
	}
	return id, assistant, string(text), true
}

func ClaudeTimelineID(request string) string {
	if len(request) < 5 || request[0] != 0 || int(binary.BigEndian.Uint32([]byte(request[1:5]))) != len(request)-5 {
		return ""
	}
	id := field([]byte(request[5:]), 1)
	if !chatUUID.Match(id) {
		return ""
	}
	return string(id)
}

// ClaudeReply follows the assistant UUID through its display group to the
// final text block. Conversation titles and partial deltas are not replies.
func ClaudeReply(response, assistant string) (string, string) {
	if len(response) > maxTimeline {
		return "", "wire_limit"
	}
	b := []byte(response)
	budget := maxTimeline
	var group, reply string
	reason := "missing_assistant_group"
	for len(b) > 0 {
		if len(b) < 5 {
			return "", "short_frame_header"
		}
		flag, size := b[0], int(binary.BigEndian.Uint32(b[1:5]))
		b = b[5:]
		if size < 0 || size > len(b) {
			return "", "short_frame_body"
		}
		frame := b[:size]
		b = b[size:]
		if flag > 3 {
			return "", "unknown_frame_flag"
		}
		// Connect's compression and end-of-stream flags are independent.
		if flag&1 != 0 {
			r, err := gzip.NewReader(bytes.NewReader(frame))
			if err != nil {
				return "", "compression_header"
			}
			frame, err = io.ReadAll(io.LimitReader(r, int64(budget+1)))
			r.Close()
			if err != nil {
				return "", "compression_payload"
			}
		}
		budget -= len(frame)
		if budget < 0 {
			return "", "decoded_limit"
		}
		if flag&2 != 0 {
			var trailer *struct {
				Error json.RawMessage `json:"error"`
			}
			if len(b) != 0 || json.Unmarshal(frame, &trailer) != nil || trailer == nil {
				return "", "invalid_trailer"
			}
			if len(trailer.Error) != 0 {
				return "", "error_trailer"
			}
			if reply == "" {
				return "", reason
			}
			return reply, ""
		}
		update := field(frame, 1, 1)
		if g := field(update, 4); g != nil {
			if string(field(g, 2)) == assistant {
				group = string(field(g, 1))
				reason = "missing_matching_block"
			} else if group == "" {
				reason = "assistant_mismatch"
			}
		}
		if group == "" || !strings.HasPrefix(group, "dgrp_") {
			continue
		}
		block := field(update, 5)
		if string(field(block, 2)) == group && strings.HasPrefix(string(field(block, 1)), "cblk_") {
			text := field(block, 9)
			if utf8.Valid(text) && len(bytes.TrimSpace(text)) > 0 {
				reply = string(text)
			} else {
				reason = "empty_text_block"
			}
		}
	}
	return "", "missing_trailer"
}
