// Package timeline projects explicitly scoped local evidence without I/O.
package timeline

import (
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type Error struct{ Code string }

func (e *Error) Error() string { return "timeline: " + e.Code }

// HoldOutcome keeps the original refusal separate from the later decision and retry.
type HoldOutcome struct {
	Source         string        `json:"source,omitempty"`
	FinalDecision  string        `json:"final_decision,omitempty"`
	Decision       *HoldDecision `json:"decision,omitempty"`
	RetryExecution string        `json:"retry_execution"`
}

// HoldDecision is the answer to a hold: the coding agent's review, or the
// developer's answer typed in the chat. ProtectionBypass marks a developer's
// Allow once that released a protection hard block. Confirmation says how the
// developer's answer was established: "system_prompt" when they confirmed it
// outside the chat, "unverified_chat" when a chat reply is all there is, and
// empty for a record from before it was kept.
type HoldDecision struct {
	Actor              string `json:"actor"`
	Outcome            string `json:"outcome"`
	Reason             string `json:"reason,omitempty"`
	ReasonAvailability string `json:"reason_availability,omitempty"`
	ProtectionBypass   bool   `json:"protection_bypass,omitempty"`
	Confirmation       string `json:"confirmation,omitempty"`
}

type Item struct {
	ID                  string                               `json:"activity_id"`
	Kind                string                               `json:"kind"`
	Source              string                               `json:"source"`
	Title               string                               `json:"title"`
	Preview             string                               `json:"preview,omitempty"`
	PreviewTruncated    bool                                 `json:"preview_truncated,omitempty"`
	ThreadID            string                               `json:"thread_id,omitempty"`
	TurnID              string                               `json:"turn_id,omitempty"`
	OccurredAt          time.Time                            `json:"occurred_at,omitzero"`
	RecordedAt          time.Time                            `json:"recorded_at"`
	Governance          []trace.GovernanceEvidence           `json:"governance"`
	Execution           string                               `json:"execution"`
	Delivery            []string                             `json:"delivery"`
	EvidenceCount       int                                  `json:"evidence_count"`
	ContentAvailability map[string]trace.ContentAvailability `json:"content_availability"`
	Provenance          map[string][]string                  `json:"provenance"`
	Conflicts           []string                             `json:"conflicts,omitempty"`
	// Tool is the raw tool name an action ran.
	Tool string `json:"tool,omitempty"`
	// ChangedFiles are the files an apply_patch names, at most 500.
	ChangedFiles []string `json:"changed_files,omitempty"`
	// Status is the one mark the list shows (see status); empty means none.
	CheckReason string       `json:"check_reason,omitempty"`
	Status      string       `json:"status,omitempty"`
	HoldOutcome *HoldOutcome `json:"hold_outcome,omitempty"`
	Findings    []Finding    `json:"findings,omitempty"`
	// Marker describes a session event placed between turns.
	Marker *Marker `json:"marker,omitempty"`
	// GoalCheck is the post-call goal judgement of the tool call, when one
	// was recorded for it.
	GoalCheck *GoalCheck `json:"goal_check,omitempty"`
	// Snapshot is the saved work tree taken before this call ran, when OpenBox
	// let a local destructive command run on the strength of one.
	Snapshot *SnapshotRef `json:"snapshot,omitempty"`
	// MoreSnapshots are the other work trees a call that saved several of
	// them saved, so every id is on the timeline.
	MoreSnapshots []SnapshotRef `json:"more_snapshots,omitempty"`
	// SnapshotPartial is set on a call that saved a snapshot while another
	// snapshot of the same call was skipped or failed: some of its work trees
	// are not saved, so the call is not marked as snapshotted.
	SnapshotPartial bool `json:"snapshot_partial,omitempty"`
}

// Finding is structural evidence of a check, without captured tool content.
type Finding struct {
	Category   string `json:"category"`
	RuleID     string `json:"rule_id,omitempty"`
	ToolOutput bool   `json:"tool_output,omitempty"`
}

// Marker is a session event: a resume, a cleared or compacted context, a
// settings change or an instruction file loaded mid-session.
type Marker struct {
	Kind     string `json:"kind"` // resume | clear | compact | settings | instructions
	Title    string `json:"title,omitempty"`
	Trigger  string `json:"trigger,omitempty"`
	File     string `json:"file,omitempty"`
	Decision string `json:"decision,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// Fact preserves the evidence for each independent dimension, including each
// decision's own reason. The renderer never needs to correlate these itself.
type Fact struct {
	EvidenceID              string                        `json:"evidence_id"`
	Tool                    string                        `json:"tool,omitempty"`
	Model                   string                        `json:"model,omitempty"`
	Governance              *trace.GovernanceEvidence     `json:"governance,omitempty"`
	Execution               string                        `json:"execution,omitempty"`
	Delivery                string                        `json:"delivery,omitempty"`
	Usage                   *trace.UsageEvidence          `json:"usage,omitempty"`
	Timing                  *trace.TimingEvidence         `json:"timing,omitempty"`
	Content                 map[string]trace.ContentField `json:"content,omitempty"`
	RepresentationTruncated map[string]bool               `json:"representation_truncated,omitempty"`
}

type Activity struct {
	Item                    Item                          `json:"activity"`
	Content                 map[string]trace.ContentField `json:"content"`
	RepresentationTruncated map[string]bool               `json:"representation_truncated,omitempty"`
	Facts                   []Fact                        `json:"facts"`
	Evidence                []string                      `json:"evidence"`
	Usage                   []trace.UsageEvidence         `json:"usage"`
	Timing                  []trace.TimingEvidence        `json:"timing"`
	Matches                 bool                          `json:"-"`
	Completeness            string                        `json:"-"`
	decision                decisionFacts
	groupKey                string
	tool                    string
	previewField            string
	groupTime               time.Time
	latestAt                time.Time
	searchQuery             string
	// What the list makes of this activity (see classify), and the facts it
	// needs after list mode has dropped content: allowlisted labels, captured
	// text cleaned and capped (textCut names the ones the cap cut), and the
	// prompt digest goals are matched on.
	role          string
	labels        map[string]string
	text          map[string]string
	textCut       map[string]bool
	promptDigest  string
	invocation    string
	model         string
	telemetryOnly bool
	turnEvent     bool
	// cloud: a cloud thread sent it, whose prompts are not recorded.
	cloud bool
	// bookkeepingOnly: every record is a hook's own bookkeeping (hook.in,
	// hook.out, scope, observed, session), none its main activity record.
	bookkeepingOnly bool
	// empty marks a group placeholder in Query: a selected group with no item.
	empty bool
}
