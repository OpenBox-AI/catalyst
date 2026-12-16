package timeline

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestRecordedGoalWarning(t *testing.T) {
	const pathReason = "work/pr (review) is outside the area the goal covers."
	const reminder = "OpenBox: this change may not serve the session goal.\nwork/pr (review) is outside the area the goal covers (outside_area).\nKeep the next change in the active scope."
	const assessment = "This changes billing during a login review."
	const oldAssessment = "Goal: review login. This action may drift: rewrite billing."
	const oldNotify = "OpenBox alignment warning.\n" + oldAssessment + "\nCheck the current task and adjust your next action to stay within its goal and constraints."
	for _, tc := range []struct {
		name, source, verdict, recorded, context string
		inputCaptured, sameHook, wholeReply      bool
		want, status                             string
	}{
		{"archived folder warning", "local_constraints", "notify", "not_recorded", reminder, true, true, true, pathReason, "warning"},
		{"earlier goal checker allowed with warning", "per_call", "allow", "not_recorded", oldNotify, true, true, true, oldAssessment, "warning"},
		{"new decision owns its reason", "per_call", "notify", assessment, oldNotify, true, true, true, assessment, "warning"},
		{"private input", "local_constraints", "notify", "not_recorded", reminder, false, true, true, "", "warning"},
		{"reason capture off", "local_constraints", "notify", "capture_disabled", reminder, true, true, true, "", "warning"},
		{"different invocation of same call", "local_constraints", "notify", "not_recorded", reminder, true, false, true, "", "warning"},
		{"truncated hook reply", "local_constraints", "notify", "not_recorded", reminder, true, true, false, "", "warning"},
		{"unrelated hook text", "local_constraints", "notify", "not_recorded", "The provider said (outside_area).", true, true, true, "", "warning"},
		{"quoted goal sentence", "per_call", "allow", "not_recorded", "OpenBox alignment warning.\n" + oldAssessment + "\nThis is an example.", true, true, true, "", "ok"},
		{"ordinary allow", "per_call", "allow", "not_recorded", "continue", true, true, true, "", "ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := func(stage string, offset int) trace.Record {
				r := toolRecord("codex", "archive", "pre", "succeeded")
				r.Stage, r.EventType = stage, "PreToolUse"
				r.Activity.Labels = map[string]string{trace.LabelHook: "PreToolUse"}
				r.TS = testTime.Add(time.Duration(offset) * time.Second)
				return r
			}
			put := func(r *trace.Record, name string, field trace.ContentField) {
				r.Activity.Content = map[string]trace.ContentAvailability{name: field.Availability()}
				r.Detail = map[string]any{"content": map[string]trace.ContentField{name: field}}
			}
			input := record("activity.local", 0)
			if tc.inputCaptured {
				put(&input, "input", trace.CaptureField("git archive HEAD | tar -x -C 'work/pr (review)'", true, true))
			}
			check := record("activity.governance", 1)
			check.Activity.Governance = &trace.GovernanceEvidence{Source: tc.source, Verdict: tc.verdict}
			reason := trace.ContentField{State: tc.recorded}
			if tc.recorded == assessment {
				reason = trace.CaptureField(assessment, true, true)
			}
			put(&check, "reason", reason)
			out := record(trace.StageHookOut, 2)
			if !tc.sameHook {
				out.HookInvocationID = "different-pre"
			}
			wire, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
				"hookEventName": "PreToolUse", "additionalContext": "private-goal-canary\n" + tc.context}})
			out.Detail = map[string]any{"stdout": string(wire)}
			if !tc.wholeReply {
				out.Detail["stdout"] = map[string]any{"truncated": true, "head": string(wire)}
			}
			allow := record("activity.governance", 3)
			allow.Activity.Governance = &trace.GovernanceEvidence{Source: "evaluate", Verdict: "ALLOW"}
			if tc.status == "warning" {
				put(&allow, "reason", trace.CaptureField("Organization policy allowed the call.", true, true))
			}
			a := projectForTest(t, input, check, out, allow)[0]
			got := a.Content["reason"].Value
			if a.Item.Status != tc.status || (got == nil) != (tc.want == "") || got != nil && *got != tc.want {
				t.Fatalf("status %q, reason %v, want %q %q", a.Item.Status, a.Content["reason"], tc.status, tc.want)
			}
			raw, _ := json.Marshal(a)
			if strings.Contains(string(raw), "private-goal-canary") {
				t.Fatal("the goal surrounding the warning was displayed")
			}
		})
	}
}
