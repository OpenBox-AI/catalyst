package main

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type goalCoverageView struct {
	Gaps    int                  `json:"gaps"`
	Reasons []goalCoverageReason `json:"reasons"`
}

type goalCoverageReason struct {
	Check  string `json:"check"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

func goalCoveragePrefilter(line []byte) bool {
	return bytes.Contains(line, []byte(`"drift_judged"`)) || bytes.Contains(line, []byte(`"goal_coverage"`)) ||
		bytes.Contains(line, []byte(`"`+trace.StagePerCall+`"`)) && bytes.Contains(line, []byte(`"catalyst"`))
}

func structuralGoalTrace(r trace.Record) bool {
	return r.Stage == trace.StageGateVerdict && r.Detail["kind"] == "drift_judged"
}

func summarizeGoalCoverage(recs []trace.Record) *goalCoverageView {
	type source struct{ provider, scope, id string }
	seen := map[source]struct{}{}
	counts := map[[2]string]int{}
	view := goalCoverageView{}
	add := func(check, reason string) {
		view.Gaps++
		counts[[2]string{check, reason}]++
	}
	for _, r := range recs {
		o, ok := constraints.CheckOccurrenceOf(r)
		if ok && o.Check == constraints.CheckGoalCoverage && o.Coverage == "unavailable" {
			key := source{o.Provider, o.SessionRef, o.ID}
			if _, duplicate := seen[key]; !duplicate {
				seen[key] = struct{}{}
				add("evaluator", o.Rule)
			}
		}
		// The Catalyst goal check that could not decide is a gap too; the
		// activity figures split it by what the call did instead.
		if call, ok := catalystCallOf(r); ok && slices.ContainsFunc(call.rows, func(row catalystRow) bool {
			return row.source == "goal" && row.applied() && row.undecided
		}) {
			add("catalyst", "undecided")
		}
		if structuralGoalTrace(r) && r.Detail["drift_unavailable"] == true {
			reason, _ := r.Detail["drift_reason_code"].(string)
			switch reason {
			case constraints.ReasonUnsupportedMutation, constraints.ReasonFileBudgetUnavailable:
			default:
				reason = "unspecified"
			}
			// The structural gate already records one observation per
			// evaluation. Its intervention is a projection, not a second gap.
			add("structural", reason)
		}
	}
	if view.Gaps == 0 {
		return nil
	}
	for k, n := range counts {
		view.Reasons = append(view.Reasons, goalCoverageReason{Check: k[0], Reason: k[1], Count: n})
	}
	slices.SortFunc(view.Reasons, func(a, b goalCoverageReason) int {
		if byCheck := strings.Compare(a.Check, b.Check); byCheck != 0 {
			return byCheck
		}
		return strings.Compare(a.Reason, b.Reason)
	})
	return &view
}

func printGoalCoverage(w io.Writer, view *goalCoverageView) {
	if view == nil {
		return
	}
	fmt.Fprintf(w, "  Goal check coverage gaps: %d\n", view.Gaps)
	for _, r := range view.Reasons {
		fmt.Fprintf(w, "    %s, %s: %d\n", r.Check, strings.ReplaceAll(r.Reason, "_", " "), r.Count)
	}
}

// legacyGoalAssessments joins only notices whose existing writer digest can
// be proven from one structural gate record. Time proximity does not prove
// association, and a raw provider session or tool ID alone is not sufficient.
func legacyGoalAssessments(history []intervention.Entry, recs []trace.Record) map[string]string {
	candidates := map[string][]intervention.Entry{}
	for _, e := range history {
		if e.GoalAssessment == "" && e.Outcome == intervention.Notify && e.QuestionID == "" &&
			hasGoalDriftCause(e.Cause) && strings.HasPrefix(e.SessionRef, "sref1_") {
			candidates[e.SessionID] = append(candidates[e.SessionID], e)
		}
	}
	matches := map[string]string{}
	for _, r := range recs {
		if !structuralGoalTrace(r) || r.Outcome != "local_notify" {
			continue
		}
		tool, _ := r.Detail["tool_use_id"].(string)
		if tool == "" {
			continue
		}
		var matched string
		for _, e := range candidates[r.SessionID] {
			if (r.Provider != "" && r.Provider != e.Provider) ||
				(r.SessionRef != "" && r.SessionRef != e.SessionRef) {
				continue
			}
			scope := strings.TrimPrefix(e.SessionRef, "sref1_")
			if intervention.StableID(scope, intervention.Notify, tool, e.GoalRevision) != e.ID {
				continue
			}
			if matched != "" && matched != e.ID {
				matched = ""
				break
			}
			matched = e.ID
		}
		if matched == "" {
			continue
		}
		assessment := structuralAssessmentOf(r)
		if prior, ok := matches[matched]; ok && prior != assessment {
			assessment = ""
		}
		matches[matched] = assessment
	}
	return matches
}

func structuralAssessmentOf(r trace.Record) string {
	raw, known := r.Detail["drift_signals"]
	unavailable, hasCoverage := r.Detail["drift_unavailable"].(bool)
	if !known || !hasCoverage {
		return ""
	}
	signals, list := raw.([]any)
	if raw != nil && !list {
		return ""
	}
	for _, v := range signals {
		if s, ok := v.(string); !ok || s == "" {
			return ""
		}
	}
	drift := len(signals) > 0
	switch {
	case drift && unavailable:
		return intervention.GoalBoth
	case drift:
		return intervention.GoalDrift
	case unavailable:
		return intervention.GoalUnavailable
	default:
		return ""
	}
}

func hasGoalDriftCause(cause string) bool {
	return slices.Contains(strings.Split(cause, ","), constraints.CauseDrift)
}

func alignmentGoalCause(e intervention.Entry, legacy map[string]string) (cause string, confirmed bool) {
	if !hasGoalDriftCause(e.Cause) || (e.Outcome != intervention.Notify && e.Outcome != intervention.Blocked) {
		return e.Cause, false
	}
	assessment := e.GoalAssessment
	if assessment == "" {
		assessment = legacy[e.ID]
	}
	var goal string
	switch assessment {
	case intervention.GoalDrift:
		return e.Cause, true
	case intervention.GoalBoth:
		goal, confirmed = "drift,goal_coverage", true
	case intervention.GoalUnavailable:
		goal = "goal_coverage"
	default:
		goal = "goal_assessment_unknown"
	}
	parts := strings.Split(e.Cause, ",")
	for i := range parts {
		if parts[i] == constraints.CauseDrift {
			parts[i] = goal
		}
	}
	return strings.Join(parts, ","), confirmed
}
