// Package mcpguard evaluates the tool calls on an explicitly wrapped MCP
// stdio connection while relaying the rest of the JSON-RPC traffic.
package mcpguard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	maxFrameBytes   = 4 * 1024 * 1024
	maxPendingCalls = 1024
)

type Check struct {
	// Arguments is the validated original object for shell-bearing calls.
	// Keep the pre-existing evidence rendering independent of its formatting.
	Arguments string
	Tool      string
	Content   string
	Response  bool
}

// Decide returns whether to forward a request or result. The two directions
// can call it concurrently. The content is untrusted and may contain secrets.
type Decide func(context.Context, Check) bool

type proxy struct {
	context context.Context
	decide  Decide
	client  io.Writer
	server  io.Writer

	clientMu sync.Mutex
	callsMu  sync.Mutex
	calls    map[string]string
}

type message map[string]json.RawMessage

// MCP fields drive authorization on both sides of the process boundary.
// Reject duplicate keys here so another JSON parser cannot choose a
// different method, request ID or argument object from the same frame.
func (m *message) UnmarshalJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return errors.New("expected MCP JSON object")
	}
	object := make(message)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return errors.New("invalid MCP JSON member")
		}
		if _, exists := object[key]; exists {
			return errors.New("duplicate MCP JSON member")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		object[key] = value
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return errors.New("invalid MCP JSON object")
	}
	*m = object
	return nil
}

func (m message) method() string {
	var method string
	_ = json.Unmarshal(m["method"], &method)
	return method
}

func relay(src io.Reader, forward func(message, []byte) error) error {
	reader := bufio.NewReaderSize(src, 32*1024)
	for {
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			line, err = readLargeFrame(reader, line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return errors.New("incomplete MCP stdio frame")
			}
			return err
		}
		var msg message
		var version string
		if !utf8.Valid(line) || json.Unmarshal(line, &msg) != nil ||
			json.Unmarshal(msg["jsonrpc"], &version) != nil || version != "2.0" {
			return errors.New("expected one MCP JSON-RPC 2.0 message per line")
		}
		method, result, rpcError := msg["method"], msg["result"], msg["error"]
		switch {
		case len(method) != 0 && (msg.method() == "" || len(result) != 0 || len(rpcError) != 0):
			return errors.New("invalid MCP JSON-RPC method frame")
		case len(method) == 0 && (len(result) == 0) == (len(rpcError) == 0):
			return errors.New("invalid MCP JSON-RPC response frame")
		}
		if err := forward(msg, line); err != nil {
			return err
		}
	}
}

// Copy only when the message exceeds the reader's small steady-state buffer.
func readLargeFrame(reader *bufio.Reader, first []byte) ([]byte, error) {
	line := append([]byte(nil), first...)
	for {
		part, err := reader.ReadSlice('\n')
		if len(line)+len(part) > maxFrameBytes {
			return nil, errors.New("MCP stdio frame exceeds 4 MiB")
		}
		line = append(line, part...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

func (p *proxy) fromClient(msg message, line []byte) error {
	if msg.method() == "tools/call" {
		key, ok := requestKey(msg["id"])
		if !ok {
			return errors.New("MCP tools/call requires a string or integer request ID")
		}
		check, err := callCheck(msg["params"])
		if err != nil {
			return err
		}
		p.callsMu.Lock()
		_, duplicate := p.calls[key]
		full := len(p.calls) >= maxPendingCalls
		p.callsMu.Unlock()
		if duplicate {
			return errors.New("duplicate outstanding MCP tool request ID")
		}
		if full {
			return errors.New("MCP stdio outstanding tool call limit reached")
		}
		if !p.decide(p.context, check) {
			return p.block(msg["id"], "OpenBox blocked this MCP tool call.")
		}
		p.callsMu.Lock()
		p.calls[key] = check.Tool
		p.callsMu.Unlock()
	}
	_, err := p.server.Write(line)
	return err
}

func (p *proxy) fromServer(msg message, line []byte) error {
	// A server can issue a request using the same ID as a client tool call.
	// Look up IDs only on responses, where there is no method member.
	if len(msg["method"]) == 0 {
		if key, ok := requestKey(msg["id"]); ok {
			p.callsMu.Lock()
			tool := p.calls[key]
			delete(p.calls, key)
			p.callsMu.Unlock()
			if tool != "" {
				if rpcError := msg["error"]; len(rpcError) != 0 {
					if !validRPCError(rpcError) {
						return errors.New("invalid MCP tool response error")
					}
					return p.writeClient(line)
				}
				content, err := resultContent(msg["result"])
				if err != nil {
					return err
				}
				if content != "" && !p.decide(p.context, Check{Tool: tool, Content: content, Response: true}) {
					return p.block(msg["id"], "OpenBox withheld this MCP tool result.")
				}
			}
		}
	}
	return p.writeClient(line)
}

func validRPCError(raw json.RawMessage) bool {
	var obj message
	var text string
	if json.Unmarshal(raw, &obj) != nil || len(obj["code"]) == 0 ||
		len(obj["message"]) == 0 || obj["message"][0] != '"' || json.Unmarshal(obj["message"], &text) != nil {
		return false
	}
	key, ok := requestKey(obj["code"])
	return ok && strings.HasPrefix(key, "n:")
}

// Preserve original ID bytes on the wire and use decoded values for matching.
func requestKey(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	if raw[0] == '"' {
		var id string
		err := json.Unmarshal(raw, &id)
		return "s:" + id, err == nil
	}
	// Normalize equivalent numeric IDs exactly, including 1, 1.0 and 1e0.
	// Bound the numeric token and exponent before using arbitrary precision.
	if len(raw) > 64 || raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
		return "", false
	}
	number := string(raw)
	if offset := strings.IndexAny(number, "Ee"); offset >= 0 {
		exponent, err := strconv.Atoi(number[offset+1:])
		if err != nil || exponent < -64 || exponent > 64 {
			return "", false
		}
	}
	id, ok := new(big.Rat).SetString(number)
	if !ok || !id.IsInt() {
		return "", false
	}
	return "n:" + id.Num().String(), true
}

func callCheck(raw json.RawMessage) (Check, error) {
	var params message
	var tool string
	if json.Unmarshal(raw, &params) != nil || json.Unmarshal(params["name"], &tool) != nil || tool == "" {
		return Check{}, errors.New("MCP tools/call requires a tool name")
	}
	var content strings.Builder
	var args string
	content.WriteString(tool)
	content.WriteByte(' ')
	if raw := params["arguments"]; len(raw) != 0 {
		arguments := json.NewDecoder(bytes.NewReader(raw))
		if start, err := arguments.Token(); err != nil || start != json.Delim('{') {
			return Check{}, errors.New("MCP tools/call arguments must be an object")
		}
		seen := make(map[string]bool)
		// The input is already valid JSON. Read in wire order so checks that
		// look across arguments see a stable rendering of the received object.
		for arguments.More() {
			token, err := arguments.Token()
			key, ok := token.(string)
			if err != nil || !ok || seen[key] {
				return Check{}, errors.New("invalid or duplicate MCP tools/call argument")
			}
			var value json.RawMessage
			if arguments.Decode(&value) != nil {
				return Check{}, errors.New("invalid MCP tools/call argument")
			}
			if len(seen) != 0 {
				content.WriteByte('\n')
			}
			seen[key] = true
			switch key {
			case "command", "cmd", "command_line":
				if args == "" {
					args = string(raw)
				}
			}
			content.WriteString(key)
			content.WriteString(": ")
			content.WriteString(evidenceValue(value))
		}
	}
	return Check{Tool: tool, Content: content.String(), Arguments: args}, nil
}

func resultContent(raw json.RawMessage) (string, error) {
	var result message
	if json.Unmarshal(raw, &result) != nil || result == nil {
		return "", errors.New("invalid MCP tool result")
	}
	var blocks []json.RawMessage
	if raw := result["content"]; len(raw) != 0 && json.Unmarshal(raw, &blocks) != nil {
		return "", errors.New("invalid MCP tool result content")
	}
	var texts []string
	for _, raw := range blocks {
		var block message
		if json.Unmarshal(raw, &block) == nil && len(block["text"]) > 0 && block["text"][0] == '"' {
			texts = append(texts, evidenceValue(block["text"]))
		} else {
			texts = append(texts, evidenceValue(raw))
		}
	}
	if structured := result["structuredContent"]; len(structured) != 0 {
		texts = append(texts, evidenceValue(structured))
	}
	return strings.Join(texts, "\n"), nil
}

func evidenceValue(raw json.RawMessage) string {
	if raw[0] == '"' {
		var value string
		_ = json.Unmarshal(raw, &value)
		return value
	}
	var compact bytes.Buffer
	_ = json.Compact(&compact, raw) // raw came from a valid parsed JSON message
	return compact.String()
}

func (p *proxy) block(id json.RawMessage, text string) error {
	result, err := json.Marshal(map[string]any{
		"isError": true,
		"content": []map[string]string{{"type": "text", "text": text}},
	})
	if err != nil {
		return err
	}
	line := append([]byte(`{"jsonrpc":"2.0","id":`), id...)
	line = append(line, `,"result":`...)
	line = append(line, result...)
	return p.writeClient(append(line, '}', '\n'))
}

func (p *proxy) writeClient(line []byte) error {
	p.clientMu.Lock()
	defer p.clientMu.Unlock()
	_, err := p.client.Write(line)
	return err
}
