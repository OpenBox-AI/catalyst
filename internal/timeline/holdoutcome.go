package timeline

import (
	"context"
	"encoding/json"
	"regexp"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

var holdFindingRef = regexp.MustCompile(`^[FW]-[0-9a-f]{24}$`)

// DeveloperChatAnswer reports the developer's answer to a Catalyst hold,
// typed in the coding-agent chat and recorded on that prompt.
func DeveloperChatAnswer(outcome string) bool {
	return outcome == "developer_allow_once" || outcome == "developer_declined"
}

// HoldReference recognizes the finding reference on existing hold,
// response and retry records. The remaining fields identify their actions.
// A hold, an agent's response and a retry are tool calls; a developer's chat
// answer is a prompt.
func HoldReference(r trace.Record) string {
	if r.Activity == nil || r.Activity.Source != "hook" {
		return ""
	}
	hook := r.Activity.Labels[trace.LabelHook]
	switch r.Stage {
	case trace.StageDecisionFinding:
		if held, _ := r.Detail["decision_required"].(bool); !held || hook != "PreToolUse" {
			return ""
		}
	case trace.StageDecisionResponse:
		agent := hook == "PreToolUse" && (r.Outcome == "agent_proceed_once" || r.Outcome == "agent_stopped")
		if !agent && !(hook == "UserPromptSubmit" && DeveloperChatAnswer(r.Outcome)) {
			return ""
		}
	case trace.StageDecisionRetry:
		if (r.Outcome != "admitted" && r.Outcome != "authorized") || hook != "PreToolUse" {
			return ""
		}
	default:
		return ""
	}
	ref, _ := r.Detail["finding_ref"].(string)
	if !holdFindingRef.MatchString(ref) {
		return ""
	}
	return ref
}

// CatalystHoldFinding identifies an ordinary workflow denial for which the hook
// offered a decision on the exact action. A hold asked in the chat may also
// be a security finding the developer can release.
func CatalystHoldFinding(r trace.Record) bool {
	source, _ := r.Detail["source"].(string)
	mode, _ := r.Detail["mode"].(string)
	held, _ := r.Detail["decision_required"].(bool)
	category, _ := r.Detail["category"].(string)
	route, _ := r.Detail["route"].(string)
	return source == "catalyst" && mode == "block" && held && r.Outcome == "block" &&
		(category == "goal" || category == "rule" || category == "constraint" || category == "security" && route == "chat") &&
		r.Stage == trace.StageDecisionFinding && r.Activity != nil && r.Activity.Source == "hook" &&
		r.Activity.Labels[trace.LabelHook] == "PreToolUse"
}

// DistinctRetry checks the three native calls after scope, provider, thread
// and finding reference have been joined by the caller. A developer's chat
// answer is a prompt, not a tool call: the hold and the retry are then the
// two distinct tool calls.
func DistinctRetry(hold, reply, retry trace.Record) bool {
	if hold.Correlation == nil || reply.Correlation == nil || retry.Correlation == nil || reply.Activity == nil {
		return false
	}
	distinct := func(a, b, c string) bool {
		return a != "" && b != "" && c != "" && a != b && a != c && b != c
	}
	if !distinct(hold.HookInvocationID, reply.HookInvocationID, retry.HookInvocationID) {
		return false
	}
	switch reply.Activity.Labels[trace.LabelHook] {
	case "PreToolUse":
		return distinct(hold.Correlation.ToolCallID, reply.Correlation.ToolCallID, retry.Correlation.ToolCallID)
	case "UserPromptSubmit":
		return DeveloperChatAnswer(reply.Outcome) && hold.Correlation.ToolCallID != "" && retry.Correlation.ToolCallID != "" &&
			hold.Correlation.ToolCallID != retry.Correlation.ToolCallID
	}
	return false
}

// HeldAnswer reports an answer to a hold that can release or stop it.
func HeldAnswer(outcome string) bool {
	return outcome == "agent_proceed_once" || outcome == "agent_stopped" || DeveloperChatAnswer(outcome)
}

func recordedFinding(r trace.Record) *Finding {
	if r.Stage != trace.StageDecisionFinding || (r.Outcome != "warn" && !CatalystHoldFinding(r)) || r.Activity == nil ||
		r.Activity.Source != "hook" || r.Activity.Kind != "tool" || r.Correlation == nil || r.Correlation.ToolCallID == "" {
		return nil
	}
	ref, _ := r.Detail["finding_ref"].(string)
	if !holdFindingRef.MatchString(ref) {
		return nil
	}
	category, _ := r.Detail["category"].(string)
	switch category {
	case "security", "constraint", "rule", "goal":
	default:
		return nil
	}
	rule, _ := r.Detail["rule_id"].(string)
	if !labelPattern.MatchString(rule) {
		rule = ""
	}
	hook := r.Activity.Labels[trace.LabelHook]
	return &Finding{Category: category, RuleID: rule,
		ToolOutput: category == "security" && (hook == "PostToolUse" || hook == "PostToolUseFailure")}
}

type holdThread struct{ provider, scope, thread string }

type holdKey struct {
	holdThread
	ref string
}

func holdThreadOf(r trace.Record) holdThread {
	return holdThread{r.Provider, r.SessionRef, r.Correlation.ThreadID}
}

func (k holdThread) key(ref string) holdKey { return holdKey{k, ref} }

func hookRefusal(r trace.Record, source, verdict string) bool {
	if r.Activity == nil || r.Activity.Source != "hook" || r.Activity.Kind != "tool" {
		return false
	}
	g := r.Activity.Governance
	return g != nil && g.Source == source && decisionKind(g.Verdict) == verdict &&
		g.Emitted && g.Refused && g.WriteState == "complete" && decisionKind(g.Applied) == "block"
}

// HoldRefusal identifies an applied refusal whose finding can link a later retry.
func HoldRefusal(r trace.Record) bool {
	return hookRefusal(r, "personal_warn", "block") || hookRefusal(r, "catalyst", "block")
}

type holdEvidence struct {
	consumed map[string]bool
	// holds are the held findings by reference: a Catalyst hold repeated
	// before a decision keeps its finding reference.
	holds   map[holdKey][]*compactEvidence
	replies map[holdKey][]*compactEvidence
	retries map[holdKey][]*compactEvidence
	results map[holdKey][]*compactEvidence
}

func indexHoldEvidence(ctx context.Context, groups map[string][]*compactEvidence, support []compactEvidence) (holdEvidence, error) {
	h := holdEvidence{}
	for identity, rows := range groups {
		if err := ctx.Err(); err != nil {
			return h, err
		}
		for _, row := range rows {
			if hookRefusal(row.record, "personal_warn", "consumed") {
				if h.consumed == nil {
					h.consumed = map[string]bool{}
				}
				h.consumed[identity] = true
			}
		}
		for _, row := range rows {
			h.addReference(row)
		}
	}
	for i := range support {
		if err := ctx.Err(); err != nil {
			return h, err
		}
		h.addReference(&support[i])
	}
	if len(h.results) == 0 {
		return h, nil
	}
	for identity, rows := range groups {
		if err := ctx.Err(); err != nil {
			return h, err
		}
		if !h.consumed[identity] {
			for _, row := range rows {
				h.addResult(row)
			}
		}
	}
	for i := range support {
		h.addResult(&support[i])
	}
	return h, nil
}

func (h *holdEvidence) addReference(row *compactEvidence) {
	if row.holdRef == "" {
		return
	}
	r := row.record
	prompt := r.Stage == trace.StageDecisionResponse && DeveloperChatAnswer(r.Outcome)
	if r.Provider == "" || r.Correlation == nil || r.Correlation.ThreadID == "" ||
		r.Correlation.ToolCallID == "" && !prompt || r.TS.IsZero() {
		return
	}
	thread := holdThreadOf(r)
	switch {
	case r.Stage == trace.StageDecisionFinding:
		addHoldEvidence(&h.holds, thread.key(row.holdRef), row)
	case r.Stage == trace.StageDecisionResponse:
		addHoldEvidence(&h.replies, thread.key(row.holdRef), row)
	case r.Stage == trace.StageDecisionRetry:
		addHoldEvidence(&h.retries, thread.key(row.holdRef), row)
		if h.results == nil {
			h.results = make(map[holdKey][]*compactEvidence)
		}
		h.results[thread.key(r.Correlation.ToolCallID)] = nil
	}
}

// heldAgain reports another tool call held under ref after the hold at
// from and no later than the reply at to: the reply answers that last hold,
// so each earlier hold stays a held attempt with no decision.
func (h holdEvidence) heldAgain(ref holdKey, action string, from, to time.Time) bool {
	for _, row := range h.holds[ref] {
		r := row.record
		if r.Correlation.ToolCallID != action && r.TS.After(from) && !r.TS.After(to) {
			return true
		}
	}
	return false
}

func (h *holdEvidence) addResult(row *compactEvidence) {
	r := row.record
	if r.Correlation == nil || r.Correlation.ToolCallID == "" || r.TS.IsZero() {
		return
	}
	k := holdThreadOf(r).key(r.Correlation.ToolCallID)
	if _, tracked := h.results[k]; tracked && ObservedToolResult(r) != "" {
		h.results[k] = append(h.results[k], row)
	}
}

func addHoldEvidence(m *map[holdKey][]*compactEvidence, key holdKey, row *compactEvidence) {
	if *m == nil {
		*m = make(map[holdKey][]*compactEvidence)
	}
	(*m)[key] = append((*m)[key], row)
}

func holdFailureKey(r trace.Record) *claudeFailureOutput {
	if r.Provider != "claude-code" || !completeOutput(r.Activity.Content["output"]) || r.Activity.Content["output"].State != "captured" {
		return nil
	}
	var fields map[string]trace.ContentField
	data, err := json.Marshal(r.Detail["content"])
	if err != nil || json.Unmarshal(data, &fields) != nil {
		return nil
	}
	return claudeFailureFieldKey(r, fields["output"])
}

func (h holdEvidence) applyOutcome(activity *Activity, rows []*compactEvidence, listOnly bool) {
	var hold *trace.Record
	for _, row := range rows {
		if HoldRefusal(row.record) {
			hold = &row.record
			break
		}
	}
	if hold == nil {
		return
	}
	out := &HoldOutcome{RetryExecution: "not_observed"}
	workflow := hold.Activity.Governance.Source == "catalyst"
	if !workflow {
		activity.Item.HoldOutcome = out
		if activity.Item.Status == "blocked" {
			activity.Item.Status = "held"
		}
	}
	if hold.Correlation == nil || hold.Correlation.ThreadID == "" || hold.Correlation.ToolCallID == "" ||
		hold.HookInvocationID == "" || hold.TS.IsZero() {
		return
	}

	thread := holdThreadOf(*hold)
	action := hold.Correlation.ToolCallID
	var refs []holdKey
	for _, row := range rows {
		r := row.record
		if r.Stage == trace.StageDecisionFinding && (!workflow || row.workflowFinding) && row.holdRef != "" && r.HookInvocationID == hold.HookInvocationID &&
			r.Correlation != nil && holdThreadOf(r) == thread && r.Correlation.ToolCallID == action {
			refs = append(refs, thread.key(row.holdRef))
		}
	}

	if workflow && len(refs) != 0 {
		out.Source = "catalyst"
		activity.Item.HoldOutcome = out
	}
	var reply *compactEvidence
	replied := make(map[holdKey]bool, len(refs))
	for _, ref := range refs {
		for _, candidate := range h.replies[ref] {
			r := candidate.record
			if r.TS.Before(hold.TS) || r.Correlation.ToolCallID == action || r.HookInvocationID == "" ||
				r.HookInvocationID == hold.HookInvocationID || h.heldAgain(ref, action, hold.TS, r.TS) {
				continue
			}
			if reply != nil && (r.Outcome != reply.record.Outcome || r.HookInvocationID != reply.record.HookInvocationID) {
				return
			}
			replied[ref] = true
			if reply == nil || r.TS.Before(reply.record.TS) || r.TS.Equal(reply.record.TS) && candidate.id < reply.id {
				reply = candidate
			}
		}
	}
	if reply == nil {
		return
	}
	// A decision submission is hidden from the ordinary list. Find its
	// captured reason on the hold that now displays it.
	activity.Matches = activity.Matches || reply.decisionReasonMatches
	out.Decision = &HoldDecision{Actor: "coding_agent", Outcome: reply.record.Outcome, ReasonAvailability: "not_recorded"}
	if DeveloperChatAnswer(reply.record.Outcome) {
		out.Decision.Actor = "developer"
		out.Decision.ProtectionBypass = reply.protectionBypass
		out.Decision.Confirmation = reply.confirmation
	}
	for _, entry := range reply.content {
		if entry.name == "reason" {
			out.Decision.ReasonAvailability = entry.field.State
			if !listOnly && entry.hasText() {
				out.Decision.Reason = DecisionReasonPreview(*entry.field.Value)
			}
		}
	}
	if out.Decision.Outcome != "agent_proceed_once" && out.Decision.Outcome != "developer_allow_once" {
		return
	}

	var admittedAction, admittedInvocation string
	var admittedAt time.Time
	for _, ref := range refs {
		if workflow && !replied[ref] {
			continue
		}
		for _, retry := range h.retries[ref] {
			r := retry.record
			if workflow && (r.Outcome != "authorized" || !DistinctRetry(*hold, reply.record, r)) {
				continue
			}
			retryAction := r.Correlation.ToolCallID
			if r.TS.Before(reply.record.TS) || retryAction == action || retryAction == reply.record.Correlation.ToolCallID {
				continue
			}
			if admittedAction != "" && (admittedAction != retryAction || workflow && admittedInvocation != r.HookInvocationID) {
				return
			}
			admittedAction, admittedInvocation = retryAction, r.HookInvocationID
			if admittedAt.IsZero() || r.TS.Before(admittedAt) {
				admittedAt = r.TS
			}
		}
	}
	if admittedAction == "" {
		return
	}
	if workflow && activity.Item.Status == "blocked" {
		out.FinalDecision = "allow"
		activity.Item.Status = "allowed"
	}
	results := h.results[thread.key(admittedAction)]
	// Support can arrive in storage order. Only a strictly earlier failure
	// on the proved admitted call can explain the generic later completion.
	var failures map[claudeFailureOutput]time.Time
	for _, result := range results {
		if result.claudeFailure != nil && ObservedToolResult(result.record) == "failed" {
			if failures == nil {
				failures = make(map[claudeFailureOutput]time.Time)
			}
			key := *result.claudeFailure
			if at := failures[key]; at.IsZero() || result.record.TS.Before(at) {
				failures[key] = result.record.TS
			}
		}
	}
	var observed string
	for _, result := range results {
		if result.record.TS.Before(admittedAt) {
			return
		}
		next := ObservedToolResult(result.record)
		if next == "succeeded" && result.claudeFailure != nil {
			if at, ok := failures[*result.claudeFailure]; ok && at.Before(result.record.TS) {
				continue
			}
		}
		switch {
		case observed == "":
			observed = next
		case observed == next:
		case observed == "prevented" || next == "prevented":
			return
		case observed == "result_received":
			observed = next
		case next != "result_received":
			return
		}
	}
	if observed != "" {
		out.RetryExecution = observed
	}
}

// ObservedToolResult recognizes only native result and denial evidence.
// Other activity records can describe governance or delivery, but cannot
// establish that a tool ran.
func ObservedToolResult(r trace.Record) string {
	a := r.Activity
	if a == nil || a.Source != "hook" || (r.Stage != "activity.local" && r.Stage != "activity.mapped") {
		return ""
	}
	hook := a.Labels[trace.LabelHook]
	if r.Provider == "claude-code" && r.EventType == "PermissionDenied" && hook == "PermissionDenied" {
		return "prevented"
	}
	if a.Kind == "tool" && (r.EventType == "ToolResult" || hook == "PostToolUseFailure") {
		switch a.Execution {
		case "succeeded", "failed", "cancelled", "result_received":
			return a.Execution
		}
	}
	return ""
}
