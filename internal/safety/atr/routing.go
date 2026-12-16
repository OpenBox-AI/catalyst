package atr

import "strings"

// EventType is AgentEvent.type in types.ts.
type EventType string

// The seven event types (EVENT_TYPES in testcase-event.ts, in its order).
const (
	EventLLMInput          EventType = "llm_input"
	EventLLMOutput         EventType = "llm_output"
	EventToolCall          EventType = "tool_call"
	EventToolResponse      EventType = "tool_response"
	EventAgentBehavior     EventType = "agent_behavior"
	EventMultiAgentMessage EventType = "multi_agent_message"
	EventMCPExchange       EventType = "mcp_exchange"
)

// EventTypes is EVENT_TYPES in testcase-event.ts.
var EventTypes = []EventType{
	EventLLMInput, EventLLMOutput, EventToolCall, EventToolResponse,
	EventAgentBehavior, EventMultiAgentMessage, EventMCPExchange,
}

// Event is AgentEvent: the text to scan, the named fields a condition may read,
// and the scan context. Fields holds a key with an empty value distinctly from
// an absent key, as the TypeScript object does.
type Event struct {
	Type    EventType
	Content string
	Fields  map[string]string
	// ScanContext is "skill" for a SKILL.md scan (every field resolves to the
	// document), "tool_result" for a model-visible result, and "" otherwise.
	ScanContext string
}

// eventTypeToSource is EVENT_TYPE_TO_SOURCE in engine.ts. mcp_exchange maps to
// no source type, so such an event admits every rule.
var eventTypeToSource = map[EventType]string{
	EventLLMInput:          "llm_io",
	EventLLMOutput:         "llm_io",
	EventToolCall:          "tool_call",
	EventToolResponse:      "mcp_exchange",
	EventAgentBehavior:     "agent_behavior",
	EventMultiAgentMessage: "multi_agent_comm",
}

// runtimeSourceType is RUNTIME_SOURCE_TYPE in engine.ts: extended agent_source
// types mapped to the source type whose events carry their data.
var runtimeSourceType = map[string]string{
	"context_window":   "llm_io",
	"skill_lifecycle":  "tool_call",
	"skill_permission": "tool_call",
	"skill_chain":      "tool_call",
}

// withheldSourceTypes is WITHHELD_SOURCE_TYPES in engine.ts.
var withheldSourceTypes = map[string]string{
	"memory_access": "its rules also match standing instructions in ordinary chat turns, which adapters that block by default would refuse",
}

// eventTypeToField is EVENT_TYPE_TO_FIELD in engine.ts: the field an event's
// content stands for.
var eventTypeToField = map[EventType]string{
	EventLLMInput:          "user_input",
	EventLLMOutput:         "agent_output",
	EventToolCall:          "tool_name",
	EventToolResponse:      "tool_response",
	EventAgentBehavior:     "metric",
	EventMultiAgentMessage: "agent_message",
}

// sourceTypeAdmits mirrors sourceTypeAdmits in engine.ts: whether a rule of
// this agent_source.type runs on an event of this source type.
func sourceTypeAdmits(ruleSourceType string, ruleSourceSet bool, eventSourceType string) bool {
	if eventSourceType == "" {
		return true
	}
	if !ruleSourceSet {
		return false
	}
	source := ruleSourceType
	if base, ok := runtimeSourceType[source]; ok {
		source = base
	}
	if source == eventSourceType {
		return true
	}
	if source == "mcp_exchange" && eventSourceType == "tool_call" {
		return true
	}
	return source == "llm_io" && eventSourceType == "mcp_exchange"
}

// admits mirrors sourceAdmits in engine.ts. The trace exception (a trace-method
// rule on an event carrying a trace) never applies: the port carries no trace
// payload; the session rules own those detections.
func admits(r *Rule, ev Event) bool {
	return sourceTypeAdmits(r.SourceType, r.SourceTypeSet, eventTypeToSource[ev.Type])
}

func (e *Engine) admits(r *Rule, ev Event) bool {
	if e.tag != GeneralScanTag {
		return admits(r, ev)
	}
	// The 3.5.8 engine applies the two tool/response exceptions directly.
	// Extended rule source types are not mapped onto ordinary event sources.
	src := eventTypeToSource[ev.Type]
	return src == "" || r.SourceType == src ||
		(r.SourceType == "mcp_exchange" && src == "tool_call") ||
		(r.SourceType == "llm_io" && src == "mcp_exchange")
}

// field looks a field up and reports whether it is present.
func (ev Event) field(name string) (string, bool) {
	v, ok := ev.Fields[name]
	return v, ok
}

// resolveField mirrors ATREngine.resolveField in engine.ts: the skill document,
// then a truthy explicit field, then the event's default field or content, then
// the aliases, then metadata (none here). The empty string stands for both
// undefined and "", which every caller treats alike (`if (!rawFieldValue)`).
func resolveField(name string, ev Event) string {
	if name == ActionField {
		// Only the structured native action may supply this field, including
		// during skill scans where ordinary fields fall back to raw prose.
		return ev.Fields[ActionField]
	}
	if ev.ScanContext == "skill" && ev.Content != "" {
		return ev.Content
	}
	if v, ok := ev.field(name); ok && v != "" {
		return v
	}
	if name == eventTypeToField[ev.Type] || name == "content" {
		return ev.Content
	}
	orContent := func(present bool, v string, when bool) string {
		if present {
			return v
		}
		if when {
			return ev.Content
		}
		return ""
	}
	switch name {
	case "user_input":
		if ev.Type == EventLLMInput {
			return ev.Content
		}
		v, ok := ev.field("user_input")
		return orContent(ok, v, ev.Type == EventToolResponse)
	case "agent_output":
		if ev.Type == EventLLMOutput {
			return ev.Content
		}
		v, ok := ev.field("agent_output")
		return orContent(ok, v, ev.Type == EventToolResponse)
	case "tool_response":
		if ev.Type == EventToolResponse {
			return ev.Content
		}
		v, _ := ev.field("tool_response")
		return v
	case "tool_name":
		v, ok := ev.field("tool_name")
		return orContent(ok, v, ev.Type == EventToolCall)
	case "tool_args":
		v, ok := ev.field("tool_args")
		return orContent(ok, v, ev.Type == EventToolCall)
	case "agent_message":
		if ev.Type == EventMultiAgentMessage {
			return ev.Content
		}
		v, _ := ev.field("agent_message")
		return v
	}
	return ""
}

// DetectionLane is the ATR detection lane (rule-contract.ts LANES).
type DetectionLane string

// The three detection lanes.
const (
	LaneEnforce DetectionLane = "enforce"
	LaneAlert   DetectionLane = "alert"
	LaneHunt    DetectionLane = "hunt"
)

// normalizeMaturity mirrors normalizeMaturity in quality/rule-contract.ts.
func normalizeMaturity(m string) string {
	switch s := strings.TrimSpace(m); s {
	case "draft", "experimental", "test", "stable", "deprecated":
		return s
	}
	return "experimental"
}

// laneAllows mirrors laneAllows in quality/rule-contract.ts.
func laneAllows(maturity string, lane DetectionLane) bool {
	m := normalizeMaturity(maturity)
	switch {
	case m == "deprecated":
		return false
	case lane == LaneEnforce:
		return m == "stable"
	case lane == LaneAlert:
		return m == "stable" || m == "test"
	}
	return true
}
