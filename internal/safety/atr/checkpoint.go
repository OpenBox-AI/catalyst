package atr

import (
	"context"
	"sort"
)

// Checkpoints (srs §1.3): where content reaches the engine.
const (
	CheckpointAIRequest  = "ai_request"
	CheckpointToolCall   = "tool_call"
	CheckpointToolResult = "tool_result"
	CheckpointInventory  = "inventory"
	CheckpointSession    = "session"
)

const toolResultContext = "tool_result"

// Block is one piece of content handed to a checkpoint: the field it stands
// for (content, user_input, tool_args, tool_response, agent_output, tool_name,
// tool_description) and its text.
type Block struct {
	Field     string
	Text      string
	Truncated bool
}

// scanKind says which engine entry point a checkpoint event takes.
type scanKind int

const (
	scanEvent scanKind = iota
	scanToolDefinition
	scanSkill
)

// CheckpointEvent is one evaluation a checkpoint produces.
type CheckpointEvent struct {
	Event Event
	kind  scanKind
	def   ToolDefinition
}

// EventForCheckpoint maps a checkpoint's blocks to the events the TypeScript
// engine's producers would build: tool_call (tool_args and tool_name, as
// hook-handler.ts fills PreToolUse), tool_result (a tool_response event),
// ai_request (user_input or content as llm_input, which admits llm_io and
// context_window rules; agent_output as llm_output; tool_description under
// the tool-definition scope) and inventory (a skill scan). A checkpoint with
// no matching block yields no event.
func EventForCheckpoint(cp, tool string, blocks []Block) []CheckpointEvent {
	field := map[string]string{}
	for _, b := range blocks {
		if b.Text != "" {
			if cp == CheckpointToolResult && (b.Field == "tool_response" || b.Field == "content") {
				// Only presence is used here. Each value is scanned below
				// without combining it with neighbouring values.
				field[b.Field] = b.Field
				continue
			}
			if prev, ok := field[b.Field]; ok {
				field[b.Field] = prev + "\n" + b.Text
			} else {
				field[b.Field] = b.Text
			}
		}
	}
	name := tool
	if v, ok := field["tool_name"]; ok {
		name = v
	}
	var out []CheckpointEvent
	toolEvent := func(t EventType, content string) {
		f := map[string]string{"content": content}
		if name != "" {
			f["tool_name"] = name
		}
		if v, ok := field["tool_args"]; ok {
			f["tool_args"] = v
		}
		out = append(out, CheckpointEvent{Event: Event{Type: t, Content: content, Fields: f}})
	}
	switch cp {
	case CheckpointToolCall:
		content := firstNonEmpty(field["tool_args"], field["content"])
		if content != "" {
			toolEvent(EventToolCall, content)
		}
	case CheckpointToolResult:
		resultField := "tool_response"
		if field[resultField] == "" {
			resultField = "content"
		}
		for _, b := range blocks {
			if b.Field != resultField || b.Text == "" {
				continue
			}
			toolEvent(EventToolResponse, b.Text)
			out[len(out)-1].Event.ScanContext = toolResultContext
		}
	case CheckpointAIRequest:
		if in := firstNonEmpty(field["user_input"], field["content"]); in != "" {
			out = append(out, CheckpointEvent{Event: Event{Type: EventLLMInput, Content: in, Fields: map[string]string{"content": in, "user_input": in}}})
		}
		if v := field["agent_output"]; v != "" {
			out = append(out, CheckpointEvent{Event: Event{Type: EventLLMOutput, Content: v, Fields: map[string]string{"content": v, "agent_output": v}}})
		}
		if v := field["tool_description"]; v != "" {
			out = append(out, CheckpointEvent{kind: scanToolDefinition, def: ToolDefinition{Name: name, Description: v}})
		}
	case CheckpointInventory:
		doc := firstNonEmpty(field["content"], field["tool_description"], field["tool_response"])
		if doc != "" {
			out = append(out, CheckpointEvent{kind: scanSkill, Event: Event{Content: doc}})
		}
	}
	return out
}

// ScanCheckpoint evaluates a checkpoint's content in scanner windows: each
// event's content is split into overlapping chunks (ScannerChunks), and the
// matches are deduplicated per rule. Rules in skip categories do not run.
func (e *Engine) ScanCheckpoint(ctx context.Context, cp, tool string, blocks []Block, skip []string) []Match {
	return e.ScanCheckpointWithCoverage(ctx, cp, tool, blocks, skip).Matches
}

// CheckpointScan keeps coverage separate from the winning match for each rule.
// A match in one window can coexist with a gap in another window.
type CheckpointScan struct {
	Matches     []Match
	Truncated   bool
	Unavailable bool
	TimedOut    bool
	Segmented   bool
	// Reviewed lists rules whose match in this text the caller proved to be
	// something else. The match is kept, and it does not decide.
	Reviewed []string
}

// ScanCheckpointWithCoverage evaluates the checkpoint and reports gaps even
// when they have no surviving match to carry that information.
func (e *Engine) ScanCheckpointWithCoverage(ctx context.Context, cp, tool string, blocks []Block, skip []string) CheckpointScan {
	return e.scanCheckpoint(ctx, cp, tool, blocks, skip, ScannerChunks, nil)
}

func (e *Engine) scanCheckpoint(ctx context.Context, cp, tool string, blocks []Block, skip []string, windows func(string) ([]string, bool), configureEvent func(*Event)) CheckpointScan {
	scope := evalScope{}
	if len(skip) > 0 {
		scope.skip = map[string]bool{}
		for _, s := range skip {
			scope.skip[s] = true
		}
	}
	anyTruncated := false
	for _, b := range blocks {
		anyTruncated = anyTruncated || b.Truncated
	}
	seen := map[string]int{}
	events := EventForCheckpoint(cp, tool, blocks)
	out := CheckpointScan{Truncated: anyTruncated, Unavailable: len(events) == 0}
	add := func(ms []Match, truncated bool) {
		out.Truncated = out.Truncated || truncated
		for _, m := range ms {
			out.Unavailable = out.Unavailable || m.Unavailable
			out.TimedOut = out.TimedOut || (m.Unavailable && m.Reason == "timeout")
			m.Truncated = m.Truncated || truncated
			if i, ok := seen[m.RuleID]; ok {
				// A real match wins over an unavailable verdict for the rule.
				if out.Matches[i].Unavailable && !m.Unavailable {
					out.Matches[i] = m
				}
				continue
			}
			seen[m.RuleID] = len(out.Matches)
			out.Matches = append(out.Matches, m)
		}
	}
	for _, ce := range events {
		if configureEvent != nil {
			configureEvent(&ce.Event)
		}
		if ctx.Err() != nil {
			break
		}
		switch ce.kind {
		case scanToolDefinition:
			chunks, tr := windows(ce.def.Description)
			for _, ch := range chunks {
				def := ce.def
				def.Description = ch
				sc := scope
				sc.toolDefinitions = true
				add(e.evaluate(ctx, toolDefEvent(def), sc), tr || anyTruncated)
			}
		case scanSkill:
			chunks, tr := windows(ce.Event.Content)
			for _, ch := range chunks {
				add(e.scanSkillScoped(ctx, ch, scope), tr || anyTruncated)
			}
		default:
			chunks, tr := windows(ce.Event.Content)
			out.Segmented = out.Segmented || len(chunks) > 1
			for _, ch := range chunks {
				if ctx.Err() != nil {
					break
				}
				ev := ce.Event
				ev.Fields = make(map[string]string, len(ce.Event.Fields))
				for k, v := range ce.Event.Fields {
					if v == ce.Event.Content {
						v = ch
					}
					ev.Fields[k] = v
				}
				ev.Content = ch
				add(e.evaluate(ctx, ev, scope), tr || anyTruncated)
			}
		}
	}
	out.Unavailable = out.Unavailable || ctx.Err() != nil
	sort.SliceStable(out.Matches, func(i, j int) bool { return out.Matches[i].RuleID < out.Matches[j].RuleID })
	return out
}
