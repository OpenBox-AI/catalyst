package trace

import (
	"context"
	"time"
)

// Local stages for a finding shown to the coding session and a later response.
const (
	StageCatalystReminder = "catalyst.reminder"
	StageNoticeGap        = "notice.gap"
	StageDecisionFinding  = "decision.finding"
	StageDecisionNotice   = "decision.notice"
	StageDecisionResponse = "decision.response"
	StageDecisionRetry    = "decision.retry"
)

// Origin preserves the native thread before an existing parent fold. It is
// invocation-local provenance, not enough by itself to establish session scope.
type Origin struct {
	Provider, ThreadID, ParentID string
	ObservedAt                   time.Time
	Timing                       *TimingEvidence
}
type originKey struct{}

func WithOrigin(ctx context.Context, origin Origin) context.Context {
	if origin.Timing != nil {
		timing := *origin.Timing
		origin.Timing = &timing
	}
	return context.WithValue(ctx, originKey{}, origin)
}
func OriginFrom(ctx context.Context) (Origin, bool) {
	o, ok := ctx.Value(originKey{}).(Origin)
	if o.Timing != nil {
		timing := *o.Timing
		o.Timing = &timing
	}
	return o, ok
}
func CopyOrigin(dst, src context.Context) context.Context {
	if o, ok := OriginFrom(src); ok {
		return WithOrigin(dst, o)
	}
	return dst
}

// Correlation contains only explicit identities reported by a producer or
// assigned to this exact local invocation. Wire identity is an alias, not a
// cross-lane assertion that two observations describe one operation.
type Correlation struct {
	SessionContextRef string `json:"session_context_ref,omitempty"`
	RequestIdentity   string `json:"request_identity,omitempty"`
	ToolCallID        string `json:"tool_call_id,omitempty"`
	TurnID            string `json:"turn_id,omitempty"`
	ThreadID          string `json:"thread_id,omitempty"`
	ParentID          string `json:"parent_id,omitempty"`
	WireActivityID    string `json:"wire_activity_id,omitempty"`
	LaunchID          string `json:"launch_id,omitempty"`
}

// ActivityEvidence is the local recording contract. Human and tool text
// belongs in capture-gated Detail content, never in these structural facts.
type ActivityEvidence struct {
	Version    int                            `json:"version"`
	Kind       string                         `json:"kind"`
	Source     string                         `json:"source"`
	Tool       string                         `json:"tool,omitempty"`
	Model      string                         `json:"model,omitempty"`
	Execution  string                         `json:"execution,omitempty"`
	Governance *GovernanceEvidence            `json:"governance,omitempty"`
	Delivery   string                         `json:"delivery,omitempty"`
	Usage      *UsageEvidence                 `json:"usage,omitempty"`
	Timing     *TimingEvidence                `json:"timing,omitempty"`
	Content    map[string]ContentAvailability `json:"content_availability,omitempty"`
	// Labels are structural facts a hook already sends to core as allowlisted
	// metadata (a settings file path, a compaction trigger), keyed by the Label*
	// names below. Never free text: that is capture-gated content.
	Labels map[string]string `json:"labels,omitempty"`
	// Hold says how a refusal of this action was handled. An action that
	// Catalyst let through has only its Action and Acts.
	Hold *HoldEvidence `json:"hold,omitempty"`
}

// Who a held action's question was put to (HoldEvidence.Asked).
const (
	AskedDeveloper = "developer"
	// AskedAgent is a question that the acting agent may settle itself.
	AskedAgent = "agent"
	// AskedMainAgent is a sub-agent's hold, which only the main agent can put
	// to the developer.
	AskedMainAgent = "main_agent"
)

// HoldEvidence is the content-free part of a refusal: what the summary of a
// session counts. Action and Problems are digests keyed by the session's
// secret salt, so they only tell repeats apart.
type HoldEvidence struct {
	// Action is the held action without the parts of its input that only
	// describe it.
	Action string `json:"action,omitempty"`
	Asked  string `json:"asked,omitempty"`
	// Question is the number of the question in chat ("Action 2").
	Question uint64 `json:"question,omitempty"`
	// Acts is set when the action changes something or runs a program, or when
	// OpenBox does not recognize it as reading. Planning and asking are not
	// acts.
	Acts bool `json:"acts,omitempty"`
	// Guided is set when the refusal could carry a correction, so that no
	// correction means that none was given.
	Guided bool `json:"guided,omitempty"`
	// Corrected is set when the refusal gave the agent a safe way to continue.
	// The correction was about the first of Problems.
	Corrected bool     `json:"corrected,omitempty"`
	Problems  []string `json:"problems,omitempty"`
	Private   bool     `json:"private,omitempty"`
	// Reply marks a refused answer to a hold, which is not an action.
	Reply bool `json:"reply,omitempty"`
}

// Structural label keys an activity may carry. The timeline reads only these.
const (
	LabelHook          = "hook"           // the provider's hook name, e.g. "SessionStart"
	LabelSessionSource = "session_source" // SessionStart: startup, resume, clear, compact
	LabelTrigger       = "trigger"        // PreCompact: auto, manual
	LabelSettingsFile  = "file_path"      // ConfigChange and InstructionsLoaded: the file
	LabelConfigSource  = "config_source"  // ConfigChange: user_settings, project_settings, ...
	LabelMemoryType    = "memory_type"    // InstructionsLoaded: User, Project, ...
	LabelLoadReason    = "load_reason"    // InstructionsLoaded: session_start, nested_traversal, ...
	LabelCommandName   = "command_name"   // UserPromptExpansion: the slash command, without "/"
	LabelPromptID      = "prompt_id"      // the native turn id a record belongs to, when known
	LabelReviewOutcome = "review_outcome" // end-of-turn review: sent, done, skipped
	LabelReviewReason  = "review_reason"  // end-of-turn review: why it was skipped
	LabelReviewFlagged = "review_flagged" // end-of-turn review: flagged change count, decimal
)

// Capture-gated content field names the timeline shows as Claude's or the
// developer's text, in addition to prompt, input, output, reason, goal, files,
// changed and statement.
const (
	ContentQuestion     = "question"      // the question an end-of-turn review asked
	ContentSessionTitle = "session_title" // SessionStart on resume
	ContentCommandArgs  = "command_args"  // UserPromptExpansion arguments
	ContentMessage      = "message"       // MessageDisplay text Claude showed the developer
)

type GovernanceEvidence struct {
	Verdict             string `json:"verdict"`
	Source              string `json:"source"`
	Applied             string `json:"applied"`
	Emitted             bool   `json:"emitted"`
	Refused             bool   `json:"refused"`
	WriteState          string `json:"write_state,omitempty"`
	BytesExpected       int    `json:"bytes_expected,omitempty"`
	BytesWritten        int    `json:"bytes_written,omitempty"`
	EvaluatedSessionRef string `json:"evaluated_session_ref,omitempty"`
}

type UsageEvidence struct {
	Scope         string `json:"scope"`
	Input         *int   `json:"input,omitempty"`
	Output        *int   `json:"output,omitempty"`
	Total         *int   `json:"total,omitempty"`
	CacheRead     *int   `json:"cache_read,omitempty"`
	CacheCreation *int   `json:"cache_creation,omitempty"`
	// CacheSemantics is how the reader of these counts treated cache tokens
	// ("subset": inside Input; "separate": apart from it); "" when unsaid.
	CacheSemantics string `json:"cache_semantics,omitempty"`
}

type TimingEvidence struct {
	Scope string  `json:"scope"`
	Unit  string  `json:"unit"`
	Value float64 `json:"value"`
}

type ContentAvailability struct {
	WithheldReason string `json:"withheld_reason,omitempty"`
	State          string `json:"state"`
	Bytes          *int   `json:"bytes,omitempty"`
	Redacted       *bool  `json:"redacted,omitempty"`
	Truncated      *bool  `json:"truncated,omitempty"`
}

func (f ContentField) Availability() ContentAvailability {
	return ContentAvailability{State: f.State, WithheldReason: f.WithheldReason, Bytes: f.Bytes, Redacted: f.Redacted, Truncated: f.Truncated}
}

// ActivityRecord keeps recorded time under the writer's ownership. Native
// occurrence time, when supplied, is carried separately.
func ActivityRecord(kind, source string, occurred time.Time) Record {
	return Record{Stage: "activity.observed", OccurredAt: occurred, Activity: &ActivityEvidence{Version: 1, Kind: kind, Source: source}}
}
