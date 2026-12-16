package proxy

import (
	"bufio"
	"encoding/json"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
)

// unparsedReplyMarker heads a reply no reader recognised.
const unparsedReplyMarker = "[openbox: unparsed reply]\n"

// ReplyRequests maps the capture copy of a reply (at most 256 KiB, cut when
// cut is true) to the scanner request that checks it as agent_output:
// Anthropic's assembled content[].text, Responses' output[].content[].text
// from response.completed (or a non-streamed body), else the copy itself
// marked unparsed. The caller sets the provider.
func ReplyRequests(shape, sessionRef, body string, cut bool) []scanner.Request {
	if body == "" {
		return nil
	}
	var text string
	switch shape {
	case ShapeMessages:
		text = anthropicReplyText(body)
	case ShapeResponses:
		text = responsesReplyText(body)
	}
	if text == "" {
		text = unparsedReplyMarker + body
	}
	b := block("agent_output", text)
	b.Truncated = b.Truncated || cut
	return []scanner.Request{{SessionRef: sessionRef, Source: "proxy", Checkpoint: "ai_request", Blocks: []scanner.Block{b}}}
}

type outputText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func joinText(parts []outputText, kinds ...string) string {
	var out []string
	for _, p := range parts {
		for _, k := range kinds {
			if p.Type == k && p.Text != "" {
				out = append(out, p.Text)
			}
		}
	}
	return strings.Join(out, "\n")
}

func anthropicReplyText(body string) string {
	var msg struct {
		Content []outputText `json:"content"`
	}
	if json.Unmarshal([]byte(body), &msg) != nil {
		return ""
	}
	return joinText(msg.Content, "text")
}

type responseBody struct {
	Output []struct {
		Type    string       `json:"type"`
		Content []outputText `json:"content"`
	} `json:"output"`
}

func (r responseBody) text() string {
	var out []string
	for _, o := range r.Output {
		if o.Type == "message" {
			if t := joinText(o.Content, "output_text", "text"); t != "" {
				out = append(out, t)
			}
		}
	}
	return strings.Join(out, "\n")
}

func responsesReplyText(body string) string {
	trimmed := strings.TrimSpace(body)
	if strings.HasPrefix(trimmed, "{") {
		var r responseBody
		if json.Unmarshal([]byte(trimmed), &r) == nil {
			return r.text()
		}
		return ""
	}
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		var ev struct {
			Type     string       `json:"type"`
			Response responseBody `json:"response"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(data)), &ev) == nil && ev.Type == "response.completed" {
			return ev.Response.text()
		}
	}
	return ""
}
