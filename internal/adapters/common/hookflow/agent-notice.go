package hookflow

import (
	"fmt"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type AgentNoticeKind string

const (
	NoticeFinding AgentNoticeKind = "finding"
	NoticeGap     AgentNoticeKind = "gap"
	NoticeNote    AgentNoticeKind = "note"
)

type AgentNotice struct {
	Kind       AgentNoticeKind
	Source     string
	Ref        string
	Subject    string
	Reason     string
	Next       string
	ReasonCode string
}

type GapRecord struct {
	Source, Ref, Hook, ToolKind, ReasonCode string
}

var gapReasonCodes = map[string]bool{
	"extraction_unavailable": true,
	"rules_unavailable":      true, "group_window": true, "hook_fault": true, "safety_unavailable": true, "output_limit": true,
	"rules_not_checked": true, "judge_unavailable": true, "evidence_withheld": true,
	"judge_undecided": true, "observation_unmeasured": true,
}

// DeliverNotices renders notices in input order. Personal-mode gaps are
// recorded without interrupting the agent.
func DeliverNotices(standalone bool, hook, toolKind string, notices []AgentNotice) (text string, gaps []GapRecord) {
	for _, n := range notices {
		switch n.Kind {
		case NoticeNote:
			text = JoinNotes(text, n.Reason)
			continue
		case NoticeGap:
			gaps = append(gaps, n.gapRecord(hook, toolKind))
			if standalone {
				continue
			}
		case NoticeFinding:
		default:
			continue
		}
		// Some native contexts already have a contract (for example the ALLOW
		// sentence or a session-start block). Preserve their wire wording.
		if n.Subject == "" && n.Next == "" {
			text = JoinNotes(text, n.Reason)
		} else {
			text = JoinNotes(text, warningText(n.Ref, n.Subject, n.Reason, n.Next))
		}
	}
	return text, gaps
}

// Only recognized metadata may enter the local coverage record. In
// particular a rule's display reference or a native tool name can be content.
func (n AgentNotice) gapRecord(hook, toolKind string) GapRecord {
	code := n.ReasonCode
	if !gapReasonCodes[code] {
		code = "other"
	}
	return GapRecord{
		Source: gapLabel(n.Source, "rule", "goal", "security", "result-safety", "observation", "hook", "delivery"),
		Ref: gapLabel(n.Ref, "goal-extraction", "session", "checkout", "hook-unavailable", "safety-unavailable", "advisory-output-limit", "rules-not-checked",
			"worktree-observation", "goal-drift", "local-check-unavailable", "model-check-unavailable",
			"judgement-unavailable", "rule-check-unavailable", "rule-state-unavailable"),
		Hook: gapLabel(hook, "ConfigChange", "CwdChanged", "DirectoryAdded", "Elicitation", "ElicitationResult",
			"FileChanged", "InstructionsLoaded", "Interrupt", "MessageDisplay", "Notification", "PermissionDenied",
			"PermissionRequest", "PostCompact", "PostLLMCall", "PostModelSwitch", "PostToolBatch", "PostToolUse",
			"PostToolUseFailure", "PreCompact", "PreLLMCall", "PreModelSwitch", "PreToolUse", "SessionEnd",
			"SessionStart", "Setup", "Stop", "StopFailure", "SubagentStart", "SubagentStop", "TaskCompleted",
			"TaskCreated", "TeammateIdle", "UserPromptExpansion", "UserPromptSubmit", "WorktreeRemove"),
		ToolKind:   gapLabel(toolKind, "shell", "file", "mcp", "prompt", "model_call", "config"),
		ReasonCode: code,
	}
}

func gapLabel(value string, allowed ...string) string {
	if slices.Contains(allowed, value) {
		return value
	}
	return "other"
}

func writeGapRecords(activity TraceActivity, gaps []GapRecord) {
	if activity.InvocationID == "" {
		return
	}
	for _, g := range gaps {
		trace.Emit(trace.Record{Stage: trace.StageNoticeGap, Provider: activity.Provider, SessionRef: activity.SessionRef,
			HookInvocationID: activity.InvocationID, EventType: g.Hook, Detail: map[string]any{
				"source": g.Source, "ref": g.Ref, "hook": g.Hook, "tool_kind": g.ToolKind, "reason_code": g.ReasonCode,
			}})
	}
}

// DeliverAgentNotices applies the installation's delivery policy and records check gaps.
func (activity TraceActivity) DeliverAgentNotices(notices ...AgentNotice) string {
	return activity.deliverNotices(devconfig.Standalone(), notices...)
}

func (activity TraceActivity) deliverNotices(personal bool, notices ...AgentNotice) string {
	kind := check.KindOf(activity.Tool)
	if kind == check.KindFileWrite {
		kind = check.KindFile
	}
	if activity.Kind == "prompt" {
		kind = PromptToolKind
	}
	text, gaps := DeliverNotices(personal, activity.Hook, kind, notices)
	writeGapRecords(activity, gaps)
	return text
}

// HookFaultNotice records a non-blocking hook fault, even on hooks that
// cannot attach additional context.
func (activity TraceActivity) HookFaultNotice(reason string) string {
	return activity.DeliverAgentNotices(AgentNotice{Kind: NoticeGap, Source: "hook", Ref: "hook-unavailable",
		Subject: activity.Hook, Reason: reason, ReasonCode: "hook_fault",
		Next: "Check the action against the current goal and rules. If hook errors continue, run openbox doctor."})
}

const warningPrefix = "OpenBox warning ["
const warningBoundary = "\n\n" + warningPrefix
const goalWarningPrefix = warningPrefix + "goal-drift]"

func warningText(ref, action, why, next string) string {
	return fmt.Sprintf(warningPrefix+"%s] about %s.\nWhy: %s\nNext: %s",
		TruncateBytes(ref, 192), TruncateBytes(action, 384), TruncateBytes(why, 3800), TruncateBytes(next, 1400))
}

func findingNotice(source, ref, subject, reason, next string) AgentNotice {
	return AgentNotice{Kind: NoticeFinding, Source: source, Ref: ref, Subject: subject, Reason: reason, Next: next}
}

func gapNotice(source, code, ref, subject, reason, next string) AgentNotice {
	return AgentNotice{Kind: NoticeGap, Source: source, ReasonCode: code, Ref: ref, Subject: subject, Reason: reason, Next: next}
}

// An unavailable security judge leaves a coverage record in every mode.
// The deciding check independently renders any required warning or hold.
func (activity TraceActivity) recordSecurityGap(gap AgentNotice) {
	activity.deliverNotices(true, gap)
}
