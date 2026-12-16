package timeline

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// governanceRecord is one activity.governance record of a tool call, with
// its captured reason when reason is not empty.
func governanceRecord(call, invocation, source, verdict, reason string, offset int) trace.Record {
	r := toolRecord("claude-code", call, invocation, "")
	r.Stage = "activity.governance"
	r.TS = testTime.Add(time.Duration(offset) * time.Second)
	r.Activity.Governance = &trace.GovernanceEvidence{Source: source, Verdict: verdict}
	if reason != "" {
		field := trace.CaptureField(reason, true, true)
		r.Activity.Content = map[string]trace.ContentAvailability{"reason": field.Availability()}
		r.Detail = map[string]any{"content": map[string]trace.ContentField{"reason": field}}
	}
	return r
}

func TestTimelineNotCheckedIsAQuietStatusWithItsReason(t *testing.T) {
	const drift = "Not checked against the goal: OpenBox could not tell which files it writes (a variable names the path)."
	const judge = "Not checked against the goal: src/app.go; the model did not answer (timeout)."
	const policy = "Organization policy allowed the call."
	for _, tc := range []struct {
		name    string
		records []trace.Record
		status  string
		reason  string
	}{
		{"drift could not read the change", []trace.Record{
			toolRecord("claude-code", "call", "pre", "succeeded"),
			governanceRecord("call", "pre", "local_constraints", "not_checked", drift, 1),
		}, "not_checked", drift},
		{"post-call judgement got no verdict", []trace.Record{
			toolRecord("claude-code", "call", "pre", "succeeded"),
			governanceRecord("call", "pre", "per_call", "not_checked", judge, 1),
		}, "not_checked", judge},
		{"a later allow keeps the note's reason", []trace.Record{
			toolRecord("claude-code", "call", "pre", "succeeded"),
			governanceRecord("call", "pre", "local_constraints", "not_checked", drift, 1),
			governanceRecord("call", "pre", "evaluate", "ALLOW", policy, 2),
		}, "not_checked", drift},
		{"a warning outranks the note and explains itself", []trace.Record{
			toolRecord("claude-code", "call", "pre", "succeeded"),
			governanceRecord("call", "pre", "local_constraints", "not_checked", drift, 1),
			governanceRecord("call", "pre", "per_call", "notify", "src/app.go may break the goal.", 2),
		}, "warning", "src/app.go may break the goal."},
		{"a block outranks the note", []trace.Record{
			toolRecord("claude-code", "call", "pre", "prevented"),
			governanceRecord("call", "pre", "local_constraints", "not_checked", drift, 1),
			governanceRecord("call", "pre", "safety", "block", "", 2),
		}, "block_not_applied", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := projectForTest(t, tc.records...)
			if len(a) != 1 {
				t.Fatalf("got %d activities, want one", len(a))
			}
			got := a[0]
			if got.Item.Status != tc.status {
				t.Fatalf("status %q, want %q", got.Item.Status, tc.status)
			}
			reason := got.Content["reason"].Value
			if (reason == nil) != (tc.reason == "") || reason != nil && *reason != tc.reason {
				t.Fatalf("reason %v, want %q", got.Content["reason"], tc.reason)
			}
			// Every reason stays on its own fact.
			var facts []string
			for _, f := range got.Facts {
				if v := f.Content["reason"].Value; v != nil {
					facts = append(facts, *v)
				}
			}
			for _, r := range tc.records {
				if g := r.Activity.Governance; g != nil && r.Detail != nil {
					want := *r.Detail["content"].(map[string]trace.ContentField)["reason"].Value
					if !slices.Contains(facts, want) {
						t.Fatalf("fact reasons %q lost %q", facts, want)
					}
				}
			}
		})
	}
	if decisionKind("NOT_CHECKED") != "not_checked" || slices.Contains(attentionStatuses, "not_checked") {
		t.Fatal("a not-checked note must be its own quiet kind, never an attention status")
	}
}

func TestTimelineNotCheckedStaysOutOfNeedsAttention(t *testing.T) {
	quiet := governanceRecord("call", "pre", "local_constraints", "not_checked", "Not checked against the goal: no file named.", 1)
	pre := toolRecord("claude-code", "call", "pre", "succeeded")
	pre.Activity.Labels = map[string]string{trace.LabelHook: "PreToolUse"}
	quiet.Activity.Labels = pre.Activity.Labels
	activities := projectForTest(t, pre, quiet)
	result, err := Query(context.Background(), testScope, "snap", activities, Filters{Attention: true}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 0 {
		t.Fatalf("a silent note asked for attention: %+v", result.Items)
	}
	all, err := Query(context.Background(), testScope, "snap", projectForTest(t, pre, quiet), Filters{}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Items) != 1 || all.Items[0].Status != "not_checked" {
		t.Fatalf("the noted call is not listed with its quiet status: %+v", all.Items)
	}
}
