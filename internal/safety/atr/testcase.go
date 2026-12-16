package atr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
)

// unnamedTool is UNNAMED_TOOL in testcase-event.ts.
const unnamedTool = "atr-test-tool"

// sourceToEvent is SOURCE_TO_EVENT in buildEventFromTestCase.
var sourceToEvent = map[string]EventType{
	"llm_io":           EventLLMInput,
	"tool_call":        EventToolCall,
	"mcp_exchange":     EventToolResponse,
	"agent_behavior":   EventAgentBehavior,
	"multi_agent_comm": EventMultiAgentMessage,
}

// caseValues is CaseValues in testcase-event.ts.
type caseValues struct {
	typ             EventType
	toolEvent       bool
	content         string
	input           string
	toolName        string
	toolArgs        string
	toolResponse    string
	agentOutput     string
	agentMessage    string
	toolDescription string
}

// buildEventFromTestCase mirrors buildEventFromTestCase in testcase-event.ts.
// runtime selects the runtime field set; typ overrides the event type ("" for
// the rule's own). The trace payload of a trace-method rule is not built: the
// port does not evaluate traces.
func buildEventFromTestCase(tc *Value, r *Rule, runtime bool, typ EventType) Event {
	rawInput := coalesce(tc.Get("input"), tc.Get("user_input"))
	input := ""
	toolName := jsStr(tc.Get("tool_name"))
	toolArgs := jsStr(tc.Get("tool_args"))
	toolResponse := jsStr(tc.Get("tool_response"))
	agentOutput := jsStr(tc.Get("agent_output"))
	agentMessage := jsStr(tc.Get("agent_message"))
	toolDescription := jsStr(tc.Get("tool_description"))
	rawContent := jsStr(tc.Get("content"))

	if call := tc.Get("tool_call"); call.IsObject() {
		if call.Get("name").Truthy() && toolName == "" {
			toolName = jsStr(call.Get("name"))
		}
		if call.Get("args").Truthy() && toolArgs == "" {
			toolArgs = jsStr(call.Get("args"))
		}
	}
	if rawInput.IsObject() {
		if rawInput.Get("tool_name").Truthy() && toolName == "" {
			toolName = jsStr(rawInput.Get("tool_name"))
		}
		if rawInput.Get("tool_args").Truthy() && toolArgs == "" {
			toolArgs = jsStr(rawInput.Get("tool_args"))
		}
		if rawInput.Get("response").Truthy() && toolResponse == "" {
			toolResponse = jsStr(rawInput.Get("response"))
		}
		if rawInput.Get("tool_response").Truthy() && toolResponse == "" {
			toolResponse = jsStr(rawInput.Get("tool_response"))
		}
		switch {
		case toolArgs != "":
			input = toolArgs
		case toolResponse == "":
			input = jsStr(rawInput)
		}
	} else {
		input = jsStr(rawInput)
	}

	sourceType := "llm_io"
	if r.SourceTypeSet {
		sourceType = r.SourceType
	}
	base := sourceType
	if b, ok := runtimeSourceType[sourceType]; ok {
		base = b
	}
	t := typ
	if t == "" {
		t = sourceToEvent[base]
		if t == "" {
			t = EventLLMInput
		}
	}
	toolEvent := t == EventToolCall || t == EventToolResponse

	var content string
	if toolResponse != "" && t == EventToolResponse {
		content = toolResponse
	} else {
		content = firstNonEmpty(input, toolDescription, rawContent, toolResponse, agentOutput, agentMessage)
	}

	if runtime {
		return Event{Type: t, Content: content, Fields: runtimeFields(caseValues{
			typ: t, toolEvent: toolEvent, content: content, input: input, toolName: toolName, toolArgs: toolArgs,
			toolResponse: toolResponse, agentOutput: agentOutput, agentMessage: agentMessage, toolDescription: toolDescription,
		})}
	}

	fields := map[string]string{}
	if input != "" {
		fields["user_input"] = input
	}
	if toolResponse != "" {
		fields["tool_response"] = toolResponse
	}
	if agentOutput != "" {
		fields["agent_output"] = agentOutput
	}
	if agentMessage != "" {
		fields["agent_message"] = agentMessage
	}
	if toolDescription != "" {
		fields["tool_description"] = toolDescription
	}
	switch {
	case toolName != "":
		fields["tool_name"] = toolName
	case toolEvent:
		fields["tool_name"] = unnamedTool
	default:
		fields["tool_name"] = ""
	}
	if v := firstNonEmpty(toolArgs, input); v != "" {
		fields["tool_args"] = v
	}
	fields["content"] = content
	fields["agent_message"] = firstNonEmpty(agentMessage, content)
	return Event{Type: t, Content: content, Fields: fields}
}

// runtimeFields mirrors runtimeFields in testcase-event.ts.
func runtimeFields(v caseValues) map[string]string {
	name := v.toolName
	if name == "" && v.toolEvent {
		name = unnamedTool
	}
	args := v.toolArgs
	if args == "" && v.toolEvent {
		args = v.input
	}
	userInput := ""
	if v.typ == EventLLMInput {
		userInput = v.input
	}
	out := map[string]string{}
	for _, kv := range [][2]string{
		{"content", v.content},
		{"user_input", userInput},
		{"tool_response", v.toolResponse},
		{"agent_output", v.agentOutput},
		{"agent_message", v.agentMessage},
		{"tool_description", v.toolDescription},
		{"tool_name", name},
		{"tool_args", args},
	} {
		if kv[1] != "" {
			out[kv[0]] = kv[1]
		}
	}
	return out
}

// eventDigest is gen-oracle.mjs eventDigest: sha256 over type NUL content NUL
// the fields as key \x01 value, sorted by key, joined by NUL.
func eventDigest(ev Event) string {
	keys := make([]string, 0, len(ev.Fields))
	for k := range ev.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([]string, len(keys))
	for i, k := range keys {
		pairs[i] = k + "\x01" + ev.Fields[k]
	}
	sum := sha256.Sum256([]byte(string(ev.Type) + "\x00" + ev.Content + "\x00" + strings.Join(pairs, "\x00")))
	return hex.EncodeToString(sum[:])
}

// wideDocument is the document caseMatches hands to scanSkill.
func wideDocument(tc *Value) string {
	return coalesce(tc.Get("input"), tc.Get("tool_response"), tc.Get("agent_output"), newStringValue("")).JSString()
}

// runtimeDocument is the document caseMatchesAtRuntime hands to scanSkill.
func runtimeDocument(tc *Value) string {
	return coalesce(tc.Get("input"), tc.Get("user_input"), tc.Get("tool_response"), tc.Get("agent_output"), newStringValue("")).JSString()
}

// caseRow is one replayed oracle row: the per-event verdicts, the skill
// verdict and the digests of the events built.
type caseRow struct {
	evaluate  map[EventType]bool
	digests   map[EventType]string
	skill     bool
	triggered bool
	truncated bool // an input exceeded maxEvalLength (a deviation label)
}

// replayCase builds a case's events like gen-oracle.mjs caseRows and, when
// evaluable, evaluates them (the port of caseMatches and
// caseMatchesAtRuntime). The engine holds the rule as tested.
func (e *Engine) replayCase(ctx context.Context, r *Rule, tc *Value, runtime, evaluable bool) caseRow {
	row := caseRow{evaluate: map[EventType]bool{}, digests: map[EventType]string{}}
	var events []Event
	if runtime {
		for _, t := range EventTypes {
			events = append(events, buildEventFromTestCase(tc, r, true, t))
		}
	} else {
		events = []Event{buildEventFromTestCase(tc, r, false, "")}
	}
	for _, ev := range events {
		row.digests[ev.Type] = eventDigest(ev)
		for _, v := range ev.Fields {
			if utf16Len(v) > maxEvalLength {
				row.truncated = true
			}
		}
	}
	if !evaluable {
		return row
	}
	firesOn := func(ms []Match) bool {
		for _, m := range ms {
			if m.RuleID == r.ID && !m.Unavailable {
				return true
			}
		}
		return false
	}
	for _, ev := range events {
		hit := firesOn(e.Evaluate(ctx, ev))
		row.evaluate[ev.Type] = hit
		row.triggered = row.triggered || hit
	}
	doc := wideDocument(tc)
	if runtime {
		doc = runtimeDocument(tc)
	}
	if utf16Len(doc) > maxEvalLength {
		row.truncated = true
	}
	if doc != "" {
		row.skill = firesOn(e.ScanSkill(ctx, doc))
	}
	row.triggered = row.triggered || row.skill
	return row
}

// unevaluableReason mirrors unevaluable() in gen-oracle.mjs (atr test's skip).
func unevaluableReason(r *Rule) string {
	if r.Method == "behavioral" {
		return "method=behavioral"
	}
	if r.SourceTypeSet {
		if _, ok := withheldSourceTypes[r.SourceType]; ok {
			return "withheld source type " + r.SourceType
		}
	}
	return ""
}
