package proxy

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Request shapes; the values equal gatewayemit.Shape's, which the lane
// passes through as strings.
const (
	ShapeMessages  = "messages"
	ShapeResponses = "responses"
	ShapeOther     = "other"
)

// Part kinds.
const (
	KindUserText      = "user_text"
	KindSystemText    = "system_text"
	KindToolResult    = "tool_result"
	KindToolUse       = "tool_use"
	KindAssistantText = "assistant_text"
	KindMedia         = "media"
	KindOther         = "other"
)

// Request is one relayed model request as the parsers see it.
type Request struct {
	// Provider is claude-code, codex or other.
	Provider string
	// SessionID is the bare carrier-header value, or "".
	SessionID string
	// Shape is ShapeMessages, ShapeResponses or ShapeOther.
	Shape string
	// Body is the decoded request body; nil when it could not be decoded.
	Body []byte
	// Window renders the fallback window for a body no parser reads.
	Window func() string
	// RequestID is a 16-hex id for this request, the finding_id locator.
	RequestID string
	// ReplyKey correlates this request with its reply ("" for none).
	ReplyKey string
	// Undecodable reports a body whose content encoding could not be read.
	Undecodable bool
}

// Parsed is a request split into typed, ordered parts.
type Parsed struct {
	Shape  string
	System *Part
	// SystemDigest and ToolsDigest are "" when the request has none.
	SystemDigest       string
	ToolsDigest        string
	Tools              []ToolDef
	Messages           []Message
	PreviousResponseID string
	Unparsed           bool
}

// Message is one conversation entry and the digest of its raw bytes with
// cache markers removed.
type Message struct {
	Digest string
	Role   string
	Parts  []Part
}

// Part is one piece of a message. Media carries no text: it is part of the
// message digest and never scanned.
type Part struct {
	Kind, Text, ToolName, ToolUseID string
	resultTexts                     []string
}

// Parse reads r by its shape. A body no parser reads, malformed JSON or an
// unknown shape becomes one unparsed user part holding r.Window().
func Parse(r Request) Parsed {
	if len(r.Body) == 0 {
		return Parsed{Shape: r.Shape, Unparsed: true}
	}
	var (
		p  Parsed
		ok bool
	)
	switch r.Shape {
	case ShapeMessages:
		p, ok = parseMessages(r.Body)
	case ShapeResponses:
		p, ok = parseResponses(r.Body)
	}
	if ok {
		p.Shape = r.Shape
		return p
	}
	return unparsed(r)
}

func unparsed(r Request) Parsed {
	p := Parsed{Shape: r.Shape, Unparsed: true}
	if r.Window == nil {
		return p
	}
	w := r.Window()
	if w == "" {
		return p
	}
	p.Messages = []Message{{Digest: Digest([]byte(w)), Role: "user", Parts: []Part{{Kind: KindUserText, Text: w}}}}
	return p
}

// messageDigest hashes a message's raw bytes without its cache markers.
func messageDigest(raw json.RawMessage) string {
	return Digest(StripCacheControl(bytes.TrimSpace(raw)))
}

// toolsDigest hashes the tools array as sent, without cache markers.
func toolsDigest(defs []json.RawMessage) string {
	if len(defs) == 0 {
		return ""
	}
	var b bytes.Buffer
	for _, d := range defs {
		b.Write(StripCacheControl(bytes.TrimSpace(d)))
		b.WriteByte('\n')
	}
	return Digest(b.Bytes())
}

// textOf reads a string or an array of blocks with a "text" field, joining
// the texts with newlines.
func textOf(raw json.RawMessage) string {
	return strings.Join(textValues(raw), "\n")
}

func textValues(raw json.RawMessage) []string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			return []string{s}
		}
		return nil
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var texts []string
	for _, b := range blocks {
		if b.Text != "" {
			texts = append(texts, b.Text)
		}
	}
	return texts
}

func resultPart(raw json.RawMessage, name, id string) Part {
	texts := textValues(raw)
	p := Part{Kind: KindToolResult, Text: strings.Join(texts, "\n"), ToolName: name, ToolUseID: id}
	if len(texts) > 1 {
		p.resultTexts = texts
	}
	return p
}

// toolWire is a tool definition's wire name: its name, else its type (a
// provider's built-in tool), else "".
func toolWire(raw json.RawMessage) string {
	var t struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	_ = json.Unmarshal(raw, &t)
	if t.Name != "" {
		return t.Name
	}
	return t.Type
}

func rawTools(defs []json.RawMessage) []ToolDef {
	out := make([]ToolDef, 0, len(defs))
	for _, d := range defs {
		out = append(out, ToolDef{Wire: toolWire(d), Def: d})
	}
	return out
}

// parseMessages reads Anthropic Messages.
func parseMessages(body []byte) (Parsed, bool) {
	var doc struct {
		System   json.RawMessage   `json:"system"`
		Tools    []json.RawMessage `json:"tools"`
		Messages []json.RawMessage `json:"messages"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return Parsed{}, false
	}
	var p Parsed
	if sys := bytes.TrimSpace(doc.System); len(sys) > 0 && !bytes.Equal(sys, []byte("null")) {
		p.System = &Part{Kind: KindSystemText, Text: textOf(sys)}
		p.SystemDigest = Digest(StripCacheControl(sys))
	}
	p.Tools = rawTools(doc.Tools)
	p.ToolsDigest = toolsDigest(doc.Tools)
	names := map[string]string{} // tool_use id -> tool name
	for _, raw := range doc.Messages {
		var m struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &m) != nil {
			return Parsed{}, false
		}
		msg := Message{Digest: messageDigest(raw), Role: m.Role}
		content := bytes.TrimSpace(m.Content)
		textKind := KindUserText
		if m.Role == "assistant" {
			textKind = KindAssistantText
		}
		if len(content) > 0 && content[0] == '"' {
			msg.Parts = []Part{{Kind: textKind, Text: textOf(content)}}
		} else {
			var blocks []json.RawMessage
			if len(content) > 0 && json.Unmarshal(content, &blocks) != nil {
				return Parsed{}, false
			}
			for _, b := range blocks {
				msg.Parts = append(msg.Parts, messagesBlock(b, textKind, names))
			}
		}
		p.Messages = append(p.Messages, msg)
	}
	return p, true
}

func messagesBlock(raw json.RawMessage, textKind string, names map[string]string) Part {
	var b struct {
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &b) != nil {
		return Part{Kind: KindOther}
	}
	switch b.Type {
	case "text":
		return Part{Kind: textKind, Text: b.Text}
	case "image", "document":
		return Part{Kind: KindMedia}
	case "tool_use", "server_tool_use":
		names[b.ID] = b.Name
		return Part{Kind: KindToolUse, ToolName: b.Name, ToolUseID: b.ID}
	case "tool_result":
		return resultPart(b.Content, names[b.ToolUseID], b.ToolUseID)
	}
	return Part{Kind: KindOther}
}
