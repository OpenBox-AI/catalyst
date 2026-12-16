package timeline

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Earlier hooks put the off-goal explanation only in their PreToolUse reply.
// Keep just the warning sentences, never the surrounding goal, rules or advice.
type recordedGoalWarning struct {
	source, verdict, reason string
}

// These are the bounded signal sentences emitted by the earlier hook format.
// A matching code in unrelated prose is insufficient.
var recordedSignalEndings = map[string]string{
	"outside_area":                         " is outside the area the goal covers",
	"file_count":                           " takes this task past the number of files it usually changes",
	"test_removed":                         " removes or skips a test",
	"dependency_manifest":                  " changes a dependency manifest",
	"goal_judge":                           " may not serve the session goal, the configured model says",
	"unavailable: unsupported_mutation":    " could not be checked against the goal",
	"unavailable: file_budget_unavailable": " could not be checked against the goal",
}

func readRecordedGoalWarning(r trace.Record) *recordedGoalWarning {
	if r.Stage != trace.StageHookOut || r.EventType != "PreToolUse" || r.HookInvocationID == "" ||
		r.Activity.Kind != "tool" || r.Activity.Source != "hook" {
		return nil
	}
	raw, ok := r.Detail["stdout"].(string)
	const drift = "OpenBox: this change may not serve the session goal."
	const alignment = "OpenBox alignment warning."
	const alignmentEnd = "Check the current task and adjust your next action to stay within its goal and constraints."
	if !ok || len(raw) > trace.MaxBodyBytes || (!strings.Contains(raw, drift) && !strings.Contains(raw, alignment)) {
		return nil // omitted and truncated bodies are markers, not complete replies
	}
	var reply struct {
		HookSpecificOutput struct {
			HookEventName, AdditionalContext string
		}
	}
	if json.Unmarshal([]byte(raw), &reply) != nil || reply.HookSpecificOutput.HookEventName != "PreToolUse" {
		return nil
	}
	lines := strings.Split(reply.HookSpecificOutput.AdditionalContext, "\n")
	// The goal and rules may be quoted above the generated warning.
	for i := len(lines) - 1; i >= 0; i-- {
		switch lines[i] {
		case drift:
			var reasons []string
			source := "local_constraints"
			for _, signal := range lines[i+1:] {
				line, ok := strings.CutSuffix(signal, ").")
				cut := strings.LastIndex(line, " (")
				if !ok || cut < 1 {
					break
				}
				text, code := line[:cut], line[cut+2:]
				if ending, known := recordedSignalEndings[code]; !known || !strings.HasSuffix(text, ending) {
					break
				}
				if code == "goal_judge" {
					source = "per_call"
				}
				reasons = append(reasons, text+".")
			}
			if len(reasons) > 0 {
				return &recordedGoalWarning{source, "remind", strings.Join(reasons, " ")}
			}
		case alignment:
			// In this format the goal sentence is the last warning before
			// the fixed closing line. A quoted or cut-off sentence is not enough.
			for j := i + 1; j+1 < len(lines); j++ {
				warning := lines[j]
				if warning == "" || warning == alignment || warning == alignmentEnd {
					break
				}
				if lines[j+1] == alignmentEnd && strings.HasPrefix(warning, "Goal: ") &&
					strings.Contains(warning, ". This action may drift: ") && strings.HasSuffix(warning, ".") {
					return &recordedGoalWarning{"per_call", "notify", strings.Clone(warning)}
				}
			}
		}
	}
	return nil
}

// A raw reply alone cannot establish that the warning belongs to the action
// or that its text may be displayed. Require the same pre-tool invocation's
// captured input and its matching local decision with a missing reason.
func (b *Builder) restoreGoalWarnings(rows []*compactEvidence) {
	if !slices.ContainsFunc(rows, func(r *compactEvidence) bool { return r.oldWarning != nil }) {
		return
	}
	inputs := map[string]bool{}
	type checkKey struct{ invocation, source string }
	checks := map[checkKey]*trace.GovernanceEvidence{}
	for _, row := range rows {
		r := row.record
		if r.Activity == nil || r.Activity.Source != "hook" {
			continue
		}
		// Before hook labels, the matching hook.out named the invocation.
		if hook := r.Activity.Labels[trace.LabelHook]; hook != "" && hook != "PreToolUse" {
			continue
		}
		if r.Stage == "activity.mapped" || r.Stage == "activity.local" {
			for _, entry := range row.content {
				if entry.name == "input" && entry.field.Value != nil {
					inputs[r.HookInvocationID] = true
				}
			}
		}
		if g := r.Activity.Governance; r.Stage == "activity.governance" && g != nil {
			key := checkKey{r.HookInvocationID, g.Source}
			_, duplicate := checks[key]
			missing := slices.ContainsFunc(row.content, func(e contentEvidence) bool {
				return e.name == "reason" && (e.field.State == "not_recorded" || e.field.State == "provider_unreported")
			})
			checks[key] = nil
			if missing && !duplicate {
				checks[key] = g
			}
		}
	}
	for i, row := range rows {
		w := row.oldWarning
		id := row.record.HookInvocationID
		if w == nil || !inputs[id] {
			continue
		}
		g := checks[checkKey{id, w.source}]
		if g == nil || (decisionKind(g.Verdict) != "warn" && !(w.source == "per_call" && g.Verdict == "allow")) {
			continue
		}
		// Only enrich the projection. The hook output remains the evidence
		// for the reason; the original governance fact stays as recorded.
		out := *row
		if g.Verdict == "allow" {
			// The old goal checker recorded allow even when it sent a warning.
			facts := *out.record.Activity
			facts.Governance = &trace.GovernanceEvidence{Verdict: w.verdict, Source: w.source, EvaluatedSessionRef: g.EvaluatedSessionRef}
			out.record.Activity = &facts
		}
		size := len(w.reason)
		preview := clip(w.reason, b.limit)
		field := trace.ContentField{State: "captured", Value: &preview, Bytes: &size}
		out.content = append(slices.Clone(row.content), contentEvidence{name: "reason", field: field,
			digest: sha256.Sum256([]byte(w.reason)), truncated: len(preview) < size})
		out.matches = out.matches || strings.Contains(strings.ToLower(w.reason), b.query)
		rows[i] = &out
	}
}
