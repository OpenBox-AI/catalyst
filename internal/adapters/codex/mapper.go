package codex

import (
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/client"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
)

const provider = "codex"

const agentToolName = provider

// Identity is the developer-agent identity the adapter emits under. Only the
// DID is needed to build events; the obx_ key and Ed25519 seed live in the
// client, never here (INV-1).
type Identity = hookflow.Identity

// Mapper translates Codex hook payloads into normalized DevEvents.
type Mapper struct {
	Identity Identity
	Now      func() time.Time // injectable clock; defaults to time.Now
	// NewID, when non-nil, overrides the idempotency-id source; used by
	// tests to pin ids.
	NewID func() string
	// CaptureContent authorizes copying content onto emitted events (on by
	// default, opt-out honored): the prompt, a tool call's input and a tool
	// result's output here, and the turn's assistant text and thinking in MapTurn.
	CaptureContent bool
	// RedactContent redacts a content body for secrets before it is attached to
	// an event. Nil ⇒ identity, which is the honest `secret_detection:false`
	// case: the text egresses unredacted (said plainly rather than hidden).
	RedactContent func(string) string
	// Finops, when non-nil, carries the usage numbers only the finops reader
	// extracted from the SessionEnd rollout jsonl.
	Finops *FinopsUsage
	// ThreadID is the ambient CODEX_THREAD_ID the hook process inherited; the id
	// of the thread this event came from, which the hook payload does not carry
	// (see HookEvent's doc comment). Structural identifiers, never content
	// (INV-2).
	ThreadID string
	// Posture, when non-nil, is the session's effective posture, attached
	// to the SessionStarted event's metadata only.
	Posture *devconfig.Posture
	// SafetyPosture is the session-start openbox_safety_posture (cloud only).
	SafetyPosture map[string]any
	// SafetyOutcome is the finding this call's safety check produced; it
	// rides on the PreToolUse or UserPromptSubmit event.
	SafetyOutcome map[string]any
	// SafetyPrivate withholds the call's content (prompt, tool input, file
	// path): a secret or personal-data check matched, or the content could
	// not be checked.
	SafetyPrivate bool
	// Evidence, when non-nil, records how much of this session's telemetry is
	// known to be undelivered at session end.
	Evidence *EvidenceState
}

// EvidenceState is a session's telemetry completeness. An alias, not a copy.
type EvidenceState = hookflow.EvidenceState

// FinopsUsage is the usage rollup the finops reader produces from a rollout:
// the four token counts, plus the model id; the ONE string the projection
// egresses (see usage.go's INV-2 note). No cost field at all: Codex's token
// path carries none, and cost is never derived here.
type FinopsUsage struct {
	Tokens *client.Tokens
	// Model is the last non-empty `turn_context.payload.model` in the rollout;
	// the model in effect when the session ended.
	Model string
}

// NewMapper returns a Mapper with production defaults (deterministic deriveID,
// time.Now clock).
func NewMapper(id Identity) Mapper {
	return Mapper{Identity: id, Now: time.Now}
}

// Map converts one hook payload into a normalized DevEvent. The bool reports
// whether an event should be emitted at all: false when the payload is
// unusable (no session id, or no valid developer DID); the caller drops it
// fail-open (INV-3), never blocking the tool call.
func (m Mapper) Map(hook HookName, e *HookEvent) (client.DevEvent, bool) {
	if !m.Identity.HasDeveloperDID() {
		return client.DevEvent{}, false
	}
	return m.mapEvent(hook, e)
}

// recordLocalActivity shares provider normalization without making a local
// identity eligible for the cloud spool or delivery path.
func (m Mapper) recordLocalActivity(hook HookName, e *HookEvent, activity hookflow.TraceActivity, allowContent bool) {
	allowContent = allowContent && !m.SafetyPrivate && !activity.ContentPrivate
	m.CaptureContent = m.CaptureContent && allowContent
	if ev, ok := m.mapEvent(hook, e); ok {
		activity.Local(ev, allowContent)
	}
}

func (m Mapper) mapEvent(hook HookName, e *HookEvent) (client.DevEvent, bool) {
	if e == nil || e.SessionID == "" {
		return client.DevEvent{}, false
	}

	now := m.clock()
	ts := now.UTC().Format(time.RFC3339Nano)

	ev := client.DevEvent{
		SchemaVersion: client.SchemaVersion,
		SessionID:     e.SessionID, // the root/continuity id; correct under forks too
		DeveloperDID:  m.Identity.DeveloperDID,
		Timestamp:     ts,
	}

	switch hook {
	case HookSessionStart:
		ev.EventType = client.EventSessionStarted
		ev.Tool = client.Tool{Name: agentToolName, Kind: client.ToolShell}
		ev.Metadata = sessionStartMetadata(e)
		if m.SafetyPosture != nil {
			ev.Metadata["openbox_safety_posture"] = m.SafetyPosture
		}
		if m.Posture != nil {
			ev.Metadata["posture"] = m.Posture.Metadata()
		}

	case HookUserPromptSubmit:
		ev.EventType = client.EventPromptSubmitted
		ev.Tool = client.Tool{Name: agentToolName, Kind: client.ToolShell}
		ev.Metadata = hookflow.Compact(map[string]any{"permission_mode": hookflow.EnumOr(e.PermissionMode, permissionModes)})
		// Off ⇒ Content stays nil and the prompt never egresses (Emit would strip it
		// anyway). The capture gate is checked first, so capture-off never builds a
		// redactor; redaction happens before attachment, which is the only
		// in-transit control there is.
		if m.CaptureContent && !m.SafetyPrivate && e.Prompt != "" {
			ev.Content = &client.Content{Prompt: m.redact(e.Prompt)}
		}

	case HookPreToolUse:
		ev.EventType = client.EventToolCall
		ev.StartedAt = ts
		ev.Tool, ev.Span = mapTool(e, "started")
		ev.Metadata = toolMetadata(e)
		if m.CaptureContent && !m.SafetyPrivate {
			if in := m.redact(toolInputExtract(e)); in != "" {
				ev.Content = &client.Content{ToolInput: in}
			}
		}

	case HookPermissionRequest:
		// A signal, not an activity: the escalation is not a second execution of
		// the tool, and Codex gives it no tool_use_id to pair with, so it can
		// never become half of an activity pair.
		ev.EventType = client.EventPermissionRequest
		kind, _, _, mcpServer, _ := classifyTool(e.ToolName)
		ev.Tool = client.Tool{Name: capStr(e.ToolName), Kind: kind}
		if kind == client.ToolMCP {
			ev.Tool.MCPServer = capStr(mcpServer)
		}
		ev.Metadata = hookflow.Compact(map[string]any{
			"permission_mode": hookflow.EnumOr(e.PermissionMode, permissionModes),
			"tool_name":       capStr(e.ToolName),
		})

	case HookSubagentStart:
		ev.EventType = client.EventSubagentStarted
		ev.Tool = client.Tool{Name: agentToolName, Kind: client.ToolShell}
		ev.Metadata = hookflow.Compact(map[string]any{
			"agent_id":   capStr(e.AgentID),
			"agent_type": capStr(e.AgentType),
		})

	case HookPreCompact, HookPostCompact:
		if hook == HookPreCompact {
			ev.EventType = client.EventPreCompact
		} else {
			ev.EventType = client.EventPostCompact
		}
		ev.Tool = client.Tool{Name: agentToolName, Kind: client.ToolShell}
		ev.Metadata = hookflow.Compact(map[string]any{"trigger": hookflow.EnumOr(e.Trigger, compactTriggers)})

	case HookStop, HookSubagentStop:
		// Deliberately (zero, false): a turn end is not a signal. It is emitted as
		// an llm_completion activity PAIR by emitTurn/MapTurn instead, which is the
		// same shape Claude Code uses and the reason no EventSubagentStopped exists
		// in the shared vocabulary.
		return client.DevEvent{}, false

	case HookPostToolUse:
		ev.EventType = client.EventToolResult
		ev.EndedAt = ts
		ev.Tool, ev.Span = mapTool(e, "completed")
		ev.Metadata = toolMetadata(e)
		// Status stays unreported: tool_response does not say whether the call
		// succeeded (see capabilities.go).
		if m.CaptureContent {
			if out := m.redact(outputText(e.ToolResponse)); out != "" {
				ev.Content = &client.Content{ToolOutput: out}
			}
		}

	case HookSessionEnd:
		ev.EventType = client.EventSessionEnded
		ev.EndedAt = ts
		ev.Tool = client.Tool{Name: agentToolName, Kind: client.ToolShell}
		ev.Metadata = hookflow.Compact(map[string]any{"reason": hookflow.EnumOr(e.Reason, reasonValues)})
		// Nil ⇒ nothing attached (finops off, or a session with no recorded token
		// counts).
		if m.Finops != nil {
			ev.Tokens = m.Finops.Tokens
			ev.Model = capStr(m.Finops.Model)
		}
		if m.Evidence != nil {
			ev.Metadata = mergeMetadata(ev.Metadata, m.Evidence.Metadata())
		}

	default:
		return client.DevEvent{}, false
	}

	ev.Metadata = mergeMetadata(ev.Metadata, m.sessionTreeMetadata(e))
	if m.SafetyOutcome != nil && (hook == HookPreToolUse || hook == HookUserPromptSubmit) {
		ev.Metadata["openbox_safety_outcome"] = m.SafetyOutcome
	}
	if m.SafetyPrivate && ev.Span != nil {
		ev.Span.FilePath = ""
	}

	ev.EventID = m.eventID(ev)
	return ev, true
}

// MapUsageRollup builds Codex's session-rollup `llm_completion` activity pair
// : the same wire carrier and the same activity_output shape Claude Code's
// per-turn pairs use, at the granularity Codex's wired hook surface offers.
func (m Mapper) MapUsageRollup(e *HookEvent) (started, completed client.DevEvent, ok bool) {
	if !m.Identity.HasDeveloperDID() {
		return client.DevEvent{}, client.DevEvent{}, false
	}
	return m.mapUsageRollup(e)
}

func (m Mapper) mapUsageRollup(e *HookEvent) (started, completed client.DevEvent, ok bool) {
	if e == nil || e.SessionID == "" || m.Finops == nil || m.Finops.Tokens == nil {
		return client.DevEvent{}, client.DevEvent{}, false
	}

	ts := m.clock().UTC().Format(time.RFC3339Nano)
	base := client.DevEvent{
		SchemaVersion: client.SchemaVersion,
		SessionID:     e.SessionID,
		DeveloperDID:  m.Identity.DeveloperDID,
		Tool:          client.Tool{Name: agentToolName, Kind: client.ToolShell},
		SessionRollup: true,
	}

	started = base
	started.EventType = client.EventTurnStarted
	started.Timestamp = ts
	started.Metadata = hookflow.Compact(map[string]any{"usage_scope": "session"})
	started.EventID = m.eventID(started)

	completed = base
	completed.EventType = client.EventTurnCompleted
	completed.Timestamp = ts
	completed.EndedAt = ts
	completed.Tokens = m.Finops.Tokens
	completed.Model = capStr(m.Finops.Model)
	completed.Metadata = hookflow.Compact(map[string]any{"usage_scope": "session"})
	completed.EventID = m.eventID(completed)

	return started, completed, true
}

func (m Mapper) sessionTreeMetadata(e *HookEvent) map[string]any {
	if m.ThreadID == "" || m.ThreadID == e.SessionID {
		return nil
	}
	return map[string]any{
		"thread_id":       capStr(m.ThreadID),
		"root_session_id": capStr(e.SessionID),
	}
}

func mergeMetadata(dst, src map[string]any) map[string]any {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]any, len(src))
	}
	for k, v := range src {
		if _, exists := dst[k]; !exists {
			dst[k] = v
		}
	}
	return dst
}

// toolMetadata identifiers only, never content (INV-2); tool_input and
// tool_response ride Content under the capture gate instead.
func toolMetadata(e *HookEvent) map[string]any {
	return hookflow.Compact(map[string]any{
		"permission_mode": hookflow.EnumOr(e.PermissionMode, permissionModes),
		"tool_use_id":     capStr(e.ToolUseID),
		"turn_id":         capStr(e.TurnID),
	})
}

// toolCall is this payload's tool invocation, classified by classifyTool so
// the observe event and the enforce gate classify a tool identically.
func toolCall(e *HookEvent) hookflow.ToolCall {
	kind, sem, fileOp, mcpServer, function := classifyTool(e.ToolName)
	return hookflow.ToolCall{
		SessionID:       e.SessionID,
		ToolName:        e.ToolName,
		ToolUseID:       e.ToolUseID,
		ToolInput:       e.ToolInput,
		PermissionMode:  e.PermissionMode,
		PermissionModes: permissionModes,
		Kind:            kind,
		Sem:             sem,
		FileOp:          fileOp,
		MCPServer:       mcpServer,
		Function:        function,
		Command:         e.command,
		FileText:        e.fileText,
		Cwd:             e.Cwd,
		Patch:           true,
	}
}

func mapTool(e *HookEvent, stage string) (client.Tool, *client.Span) {
	tc := toolCall(e)
	return tc.Tool(), tc.Span(stage)
}

// classifyTool classifies a tool by name against this adapter's builtin table
// (hookflow.ClassifyTool).
func classifyTool(name string) (kind client.ToolKind, sem, fileOp, mcpServer, function string) {
	return hookflow.ClassifyTool(name, builtinTools)
}

type toolClass hookflow.ToolClass

var builtinTools = map[string]toolClass{
	"Bash":        {client.ToolShell, "internal", ""},
	"apply_patch": {client.ToolFile, "file_write", "edit"},
}

func sessionStartMetadata(e *HookEvent) map[string]any {
	return hookflow.SessionStartMetadata(provider, e.Source, sourceValues, e.Model, e.Cwd, e.PermissionMode, permissionModes)
}

const maxIdentLen = 512

// A value outside its set is dropped (never egressed verbatim), keeping
// metadata clean.
var (
	sourceValues    = map[string]bool{"startup": true, "resume": true, "clear": true, "compact": true, "fork": true}
	reasonValues    = map[string]bool{"other": true}
	permissionModes = map[string]bool{"default": true, "acceptEdits": true, "plan": true, "dontAsk": true, "bypassPermissions": true}
	// compactTriggers is the closed enum the Pre/PostCompact schemas declare.
	compactTriggers = map[string]bool{"manual": true, "auto": true}
)

// capStr delegates so the adapters and the engine cap an identifier the same
// way; maxIdentLen stays declared here because tests read it.
func capStr(s string) string { return hookflow.CapIdent(s) }

func (m Mapper) clock() time.Time { return hookflow.NowOr(m.Now) }

// redact runs a content body through the secret detector before it is attached.
// It lives on the Mapper rather than at the call site so every caller of Map
// inherits it: the enforce gate re-maps the same hook event for its own
// DecisionRequest copy, and a call-site redactor would leave that copy raw.
func (m Mapper) redact(s string) string { return hookflow.RedactWith(m.RedactContent, s) }

func (m Mapper) eventID(ev client.DevEvent) string { return hookflow.EventIDOr(m.NewID, deriveID, ev) }

func deriveID(ev client.DevEvent) string {
	var after []string
	if tid, ok := ev.Metadata["thread_id"].(string); ok && tid != "" {
		after = append(after, tid)
	}
	return hookflow.DeriveID("cdx-", ev, nil, after)
}

// MapTurn builds one turn's llm_completion activity pair.
//
// SessionRollup is deliberately NEVER set here. That single field is what routes
// an id to the `<session>:usage:rollup` namespace; leaving it false lets
// client/payload.go derive `<session>:turn:N` (or `<session>:agent:<id>:turn:N`
// for a sidechain), which is what keeps per-turn rows from colliding with the
// SessionEnd rollup.
func (m Mapper) MapTurn(e *HookEvent, w turnWindow, index int) (started, completed client.DevEvent, ok bool) {
	if !m.Identity.HasDeveloperDID() {
		return client.DevEvent{}, client.DevEvent{}, false
	}
	return m.mapTurn(e, w, index)
}

func (m Mapper) mapTurn(e *HookEvent, w turnWindow, index int) (started, completed client.DevEvent, ok bool) {
	if e == nil || e.SessionID == "" || !w.HasUsage {
		return client.DevEvent{}, client.DevEvent{}, false
	}

	ts := m.clock().UTC().Format(time.RFC3339Nano)
	turnIndex := index
	base := client.DevEvent{
		SchemaVersion: client.SchemaVersion,
		SessionID:     e.SessionID,
		DeveloperDID:  m.Identity.DeveloperDID,
		Tool:          client.Tool{Name: agentToolName, Kind: client.ToolShell},
		TurnIndex:     &turnIndex,
		AgentID:       capStr(e.AgentID),
	}

	started = base
	started.EventType = client.EventTurnStarted
	started.Timestamp = ts
	started.StartedAt = ts
	started.Metadata = mergeMetadata(
		hookflow.Compact(map[string]any{"turn_index": turnIndex}),
		m.sessionTreeMetadata(e))
	started.EventID = m.eventID(started)

	completed = base
	completed.EventType = client.EventTurnCompleted
	completed.Timestamp = ts
	completed.EndedAt = ts
	completed.Tokens = w.tokens()
	completed.Model = capStr(w.Model)
	completed.Metadata = mergeMetadata(
		hookflow.Compact(map[string]any{"turn_index": turnIndex}),
		m.sessionTreeMetadata(e))
	// Content rides the COMPLETED half only: a turn's input is the prompt, which
	// already ships on PromptSubmitted under the same gate. Redaction happens here
	// rather than at the call site so a second caller of MapTurn inherits it.
	completed.Content = hookflow.TurnContent(m.CaptureContent, m.RedactContent, e.LastAssistantMessage, w.Thinking)
	completed.EventID = m.eventID(completed)

	return started, completed, true
}
