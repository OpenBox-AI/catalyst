package proxy

import (
	"bytes"
	"encoding/json"
)

// parseResponses reads OpenAI Responses: instructions, tools[], input (a
// string or a list of items) and previous_response_id.
func parseResponses(body []byte) (Parsed, bool) {
	var doc struct {
		Instructions       json.RawMessage   `json:"instructions"`
		Tools              []json.RawMessage `json:"tools"`
		Input              json.RawMessage   `json:"input"`
		PreviousResponseID string            `json:"previous_response_id"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return Parsed{}, false
	}
	p := Parsed{PreviousResponseID: doc.PreviousResponseID}
	if ins := bytes.TrimSpace(doc.Instructions); len(ins) > 0 && !bytes.Equal(ins, []byte("null")) {
		p.System = &Part{Kind: KindSystemText, Text: textOf(ins)}
		p.SystemDigest = Digest(ins)
	}
	p.Tools = responsesTools(doc.Tools)
	p.ToolsDigest = toolsDigest(doc.Tools)
	input := bytes.TrimSpace(doc.Input)
	switch {
	case len(input) == 0 || bytes.Equal(input, []byte("null")):
	case input[0] == '"':
		p.Messages = []Message{{Digest: messageDigest(input), Role: "user", Parts: []Part{{Kind: KindUserText, Text: textOf(input)}}}}
	default:
		var items []json.RawMessage
		if json.Unmarshal(input, &items) != nil {
			return Parsed{}, false
		}
		names := map[string]string{} // call_id -> tool name
		for _, raw := range items {
			msg, ok := responsesItem(raw, names)
			if !ok {
				return Parsed{}, false
			}
			p.Messages = append(p.Messages, msg)
		}
	}
	return p, true
}

func responsesItem(raw json.RawMessage, names map[string]string) (Message, bool) {
	var it struct {
		Type    string          `json:"type"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Name    string          `json:"name"`
		CallID  string          `json:"call_id"`
		Output  json.RawMessage `json:"output"`
	}
	if json.Unmarshal(raw, &it) != nil {
		return Message{}, false
	}
	msg := Message{Digest: messageDigest(raw)}
	switch {
	case it.Type == "message" || (it.Type == "" && it.Role != ""):
		msg.Role = it.Role
		kind := KindUserText
		switch it.Role {
		case "assistant":
			kind = KindAssistantText
		case "system", "developer":
			kind = KindSystemText
		}
		msg.Parts = responsesContent(it.Content, kind)
	case it.Type == "function_call" || it.Type == "custom_tool_call":
		names[it.CallID] = it.Name
		msg.Role = "assistant"
		msg.Parts = []Part{{Kind: KindToolUse, ToolName: it.Name, ToolUseID: it.CallID}}
	case it.Type == "function_call_output" || it.Type == "custom_tool_call_output":
		msg.Role = "tool"
		msg.Parts = []Part{resultPart(it.Output, names[it.CallID], it.CallID)}
	default:
		// reasoning and every other item the model produced.
		msg.Role = "assistant"
		msg.Parts = []Part{{Kind: KindOther}}
	}
	return msg, true
}

// responsesContent reads a message item's content: a string or a list of
// input_text / output_text / input_image / input_file parts.
func responsesContent(raw json.RawMessage, kind string) []Part {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		return []Part{{Kind: kind, Text: textOf(raw)}}
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return []Part{{Kind: KindOther}}
	}
	var out []Part
	for _, b := range blocks {
		switch b.Type {
		case "input_text", "output_text", "text":
			out = append(out, Part{Kind: kind, Text: b.Text})
		case "input_image", "input_file", "input_audio":
			out = append(out, Part{Kind: KindMedia})
		default:
			out = append(out, Part{Kind: KindOther})
		}
	}
	return out
}

// responsesTools reads Responses tools[]. Codex sends an MCP server's tools
// nested in one {"type":"namespace","name":"mcp__<server>","tools":[...]}
// entry; each nested tool becomes its own definition named
// mcp__<server>__<tool>, as Claude Code names it.
func responsesTools(defs []json.RawMessage) []ToolDef {
	out := make([]ToolDef, 0, len(defs))
	for _, d := range defs {
		var ns struct {
			Type  string            `json:"type"`
			Name  string            `json:"name"`
			Tools []json.RawMessage `json:"tools"`
		}
		if json.Unmarshal(d, &ns) == nil && ns.Type == "namespace" && len(ns.Tools) > 0 {
			for _, t := range ns.Tools {
				out = append(out, ToolDef{Wire: ns.Name + "__" + toolWire(t), Def: t})
			}
			continue
		}
		out = append(out, ToolDef{Wire: toolWire(d), Def: d})
	}
	return out
}
