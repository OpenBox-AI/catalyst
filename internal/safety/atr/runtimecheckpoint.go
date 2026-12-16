package atr

import (
	"context"
	"unicode/utf8"
)

const (
	proxyScanLimitUnits = 262_144
	runtimeWindowUnits  = 30_000
	runtimeOverlapUnits = 6_000
)

// ScanRuntimeCheckpoint evaluates tool events with the PanGuard proxy's
// UTF-16 window sizes. Only MCP tool inputs have an extra prefix cap.
// Native inputs and tool responses use the harness payload and time bounds.
func (e *Engine) ScanRuntimeCheckpoint(ctx context.Context, cp, tool string, blocks []Block, mcpToolSurface bool, skip []string) CheckpointScan {
	windows := runtimeWindows
	if mcpToolSurface && cp == CheckpointToolCall {
		windows = func(text string) ([]string, bool) {
			prefix, rest := splitUTF16(text, proxyScanLimitUnits)
			chunks, _ := runtimeWindows(prefix)
			return chunks, rest != ""
		}
	}
	return e.scanCheckpoint(ctx, cp, tool, blocks, skip, windows, func(event *Event) {
		switch event.Type {
		case EventToolCall:
			if mcpToolSurface {
				event.Type = EventMCPExchange
			}
			event.Fields = map[string]string{"tool_name": tool, "tool_input": event.Content}
			for _, b := range blocks {
				if b.Field == ActionField {
					event.Fields[ActionField] = b.Text
				}
			}
		case EventToolResponse:
			event.Fields = map[string]string{"tool_name": tool, "tool_response": event.Content}
		}
	})
}

func runtimeWindows(text string) ([]string, bool) {
	if utf16Len(text) <= maxEvalLength {
		return []string{text}, false
	}
	var chunks []string
	for len(text) != 0 {
		part, rest := splitUTF16(text, runtimeWindowUnits)
		chunks = append(chunks, part)
		if rest == "" {
			break
		}
		_, text = splitUTF16(text, runtimeWindowUnits-runtimeOverlapUnits)
	}
	return chunks, false
}

// splitUTF16 keeps PanGuard's UTF-16 offsets, including a boundary inside
// a surrogate pair. Go represents each of the resulting lone surrogates
// with the one-unit replacement rune.
func splitUTF16(text string, maxUnits int) (prefix, suffix string) {
	units := 0
	for i, char := range text {
		if units == maxUnits {
			return text[:i], text[i:]
		}
		units++
		if char > 0xffff {
			if units == maxUnits {
				replacement := string(utf8.RuneError)
				return text[:i] + replacement, replacement + text[i+utf8.RuneLen(char):]
			}
			units++
		}
	}
	return text, ""
}
