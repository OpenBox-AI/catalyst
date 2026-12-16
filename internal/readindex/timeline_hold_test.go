package readindex

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineProjectsHoldDecisionsAndObservedRetries(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.src.TraceDir, "trace-holds.jsonl")
	var lines strings.Builder
	now := time.Second
	pre := func(action string, mutate func(*trace.Record)) {
		now += time.Second
		lines.WriteString(listHookLine(t, "tool", "PreToolUse", action, now, func(r *trace.Record) {
			r.EventType = "PreToolUse"
			r.Correlation.ToolCallID = action
			mutate(r)
		}))
	}
	post := func(action, execution string, legacy bool) {
		now += time.Second
		lines.WriteString(listHookLine(t, "tool", "PostToolUse", "result-"+action, now, func(r *trace.Record) {
			r.EventType, r.Activity.Execution, r.Correlation.ToolCallID = "ToolResult", execution, action
			if legacy {
				delete(r.Activity.Labels, trace.LabelHook)
			}
		}))
	}
	refusal := func(r *trace.Record, verdict string) {
		r.Stage = "activity.governance"
		r.Activity.Governance = &trace.GovernanceEvidence{
			Source: "personal_warn", Verdict: verdict, Applied: "deny",
			Emitted: true, Refused: true, WriteState: "complete",
		}
	}

	const proceed, stop, missing = "agent_proceed_once", "agent_stopped", "not_observed"
	cases := []struct{ decision, retry, want string }{
		{proceed, "matching", "succeeded"},
		{proceed, "unreported", missing},
		{proceed, "unrelated", missing},
		{stop, "", missing},
		{stop, "", missing},
		{proceed, "matching", "failed"},
		{"", "", missing},
		{"", "", missing},
	}
	for i, tc := range cases {
		action, submission, retry := fmt.Sprintf("hold-%d", i), fmt.Sprintf("reply-%d", i), fmt.Sprintf("retry-%d", i)
		ref := fmt.Sprintf("F-%024x", i+1)
		pre(action, func(r *trace.Record) {
			r.Stage, r.Outcome = trace.StageDecisionFinding, "warn"
			r.Activity.Tool = "Read"
			r.Detail = map[string]any{"finding_ref": ref, "decision_required": true, "category": "rule", "rule_id": "external-content"}
		})
		pre(action, func(r *trace.Record) {
			refusal(r, "BLOCK")
			r.Activity.Tool = "Read"
			r.Activity.Execution = "prevented"
		})
		if tc.decision == "" {
			continue
		}
		pre(submission, func(r *trace.Record) {
			refusal(r, "consumed")
			r.Activity.Tool = "Bash"
		})
		pre(submission, func(r *trace.Record) {
			r.Stage, r.Outcome = trace.StageDecisionResponse, tc.decision
			r.Activity.Tool = "Bash"
			field := trace.CaptureField("Verified scope", true, true)
			if i == 4 {
				field = trace.ContentField{State: "not_recorded"}
			}
			r.Activity.Content = map[string]trace.ContentAvailability{"reason": field.Availability()}
			r.Detail = map[string]any{"finding_ref": ref, "content": map[string]trace.ContentField{"reason": field}}
		})
		if tc.retry != "" {
			pre(retry, func(r *trace.Record) {
				r.Stage, r.Outcome = trace.StageDecisionRetry, "admitted"
				r.Detail = map[string]any{"finding_ref": ref}
			})
		}
		switch tc.retry {
		case "matching":
			post(retry, tc.want, i == 5)
		case "unrelated":
			post("different-action", "succeeded", false)
		}
	}
	for _, writeState := range []string{"partial", "complete"} {
		pre("block-"+writeState, func(r *trace.Record) {
			refusal(r, "BLOCK")
			r.Activity.Governance.Source = "safety"
			r.Activity.Governance.WriteState = writeState
			r.Activity.Tool = "Read"
		})
	}
	appendFile(t, path, lines.String())
	f.ingest(t)

	ctx := t.Context()
	snapshot, result, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, "", timeline.Filters{Verdict: "hold"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	var blocked int
	for _, group := range result.Groups {
		blocked += group.Summary.Blocked
	}
	if blocked != 1 || result.Page.Total != 8 || len(result.Items) != 8 {
		t.Fatalf("turn block count = %d, filtered total = %d, items = %d; want one confirmed block and eight filtered holds", blocked, result.Page.Total, len(result.Items))
	}
	_, blocks, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, snapshot.Encoded, timeline.Filters{Verdict: "block"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if blocks.Page.Total != 1 || len(blocks.Items) != 1 || blocks.Items[0].Status != "blocked" {
		t.Fatalf("expected only the confirmed block: %+v", blocks)
	}
	for i, row := range result.Items {
		tc := cases[i]
		check := func(item timeline.Item, expanded bool) {
			t.Helper()
			got := item.HoldOutcome
			if got == nil || got.RetryExecution != tc.want || item.Status != "held" || item.Execution != "prevented" {
				t.Fatalf("hold %d = %+v (%+v); want retry %q and original prevented", i, got, item, tc.want)
			}
			if len(item.Findings) != 1 || item.Findings[0] != (timeline.Finding{Category: "rule", RuleID: "external-content"}) {
				t.Fatalf("hold %d findings = %+v", i, item.Findings)
			}
			if tc.decision == "" {
				if got.Decision != nil {
					t.Fatalf("hold %d inferred a decision %+v", i, got.Decision)
				}
				return
			}
			reason, availability := "", "captured"
			if i == 4 {
				availability = "not_recorded"
			} else if expanded {
				reason = "Verified scope"
			}
			want := timeline.HoldDecision{Actor: "coding_agent", Outcome: tc.decision, Reason: reason, ReasonAvailability: availability}
			if got.Decision == nil || *got.Decision != want {
				t.Fatalf("hold %d decision = %+v; want %+v", i, got.Decision, want)
			}
		}
		check(row, false)
		detail, err := f.db.ReadActivity(ctx, f.src.TraceDir, timelineTestScope, snapshot.Encoded, row.ID, 512)
		if err != nil {
			t.Fatal(err)
		}
		check(detail.Item, true)
		if len(detail.Evidence) != 2 {
			t.Fatalf("hold %d changed original investigation membership: %v", i, detail.Evidence)
		}
	}
	_, searched, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, snapshot.Encoded, timeline.Filters{Query: "Verified scope"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	var gotIDs []string
	for _, item := range searched.Items {
		gotIDs = append(gotIDs, item.ID)
	}
	wantIDs := []string{result.Items[0].ID, result.Items[1].ID, result.Items[2].ID, result.Items[3].ID, result.Items[5].ID}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("search by decision reason returned actions %v; want only the five holds with captured reasons", gotIDs)
	}
	_, hidden, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, snapshot.Encoded, timeline.Filters{Query: "Bash"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if hidden.Page.Total != 0 {
		t.Fatalf("search returned %d actions from hidden decision submissions", hidden.Page.Total)
	}
	raw, err := f.db.ReadSnapshot(ctx, timelineTestScope, snapshot.Encoded)
	if err != nil {
		t.Fatal(err)
	}
	var consumed, responses int
	if err := f.db.VisitEvidence(ctx, f.src.TraceDir, raw, func(row EvidenceRow) error {
		r := row.Record
		if g := r.Activity.Governance; g != nil && g.Verdict == "consumed" {
			consumed++
		}
		if r.Stage == trace.StageDecisionResponse {
			responses++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if consumed != 6 || responses != 6 {
		t.Fatalf("raw trace has %d submissions and %d decisions; want all 6 of each", consumed, responses)
	}

	// A legacy cache can still be filling its derived hook index. The same
	// frozen detail must resolve the conclusion from its retained records.
	if _, err := f.db.sql.Exec(`DELETE FROM hook_records WHERE stage IN ('decision.response','decision.retry')`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.sql.Exec(`INSERT OR REPLACE INTO meta(key,value) VALUES(?,?)`, hookBackfillKey, snapshot.Boundary.Watermark); err != nil {
		t.Fatal(err)
	}
	detail, err := f.db.ReadActivity(ctx, f.src.TraceDir, timelineTestScope, snapshot.Encoded, result.Items[0].ID, 512)
	if err != nil {
		t.Fatal(err)
	}
	outcome := detail.Item.HoldOutcome
	if outcome == nil || outcome.RetryExecution != "succeeded" || outcome.Decision == nil || outcome.Decision.Reason != "Verified scope" {
		t.Fatalf("legacy hook index detail lost hold evidence: %+v", outcome)
	}
}

func TestWorkflowReviewProjectsFinalAuthorization(t *testing.T) {
	const first = "F-000000000000000000000001"
	const second = "F-000000000000000000000002"
	const failureText = "Exit code 1: file removed"
	for _, tc := range []struct {
		name, retry, retryRef, reply, execution string
		allowed                                 bool
		echo                                    string
	}{
		{"approved without execution", "authorized", first, "agent_proceed_once", "", true, ""},
		{"approved and failed", "authorized", first, "agent_proceed_once", "failed", true, ""},
		{"approved retry with echoed failure", "authorized", first, "agent_proceed_once", "failed", true, "Error: " + failureText},
		{"approved retry with conflicting result", "authorized", first, "agent_proceed_once", "not_observed", true, "Error: a different result"},
		{"retry absent", "", first, "agent_proceed_once", "", false, ""},
		{"preliminary admission", "admitted", first, "agent_proceed_once", "", false, ""},
		{"unrelated retry", "authorized", "F-000000000000000000000003", "agent_proceed_once", "succeeded", false, ""},
		{"explicit stop", "authorized", first, "agent_stopped", "", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.src.TraceDir, "trace-workflow.jsonl")
			var rows []trace.Record
			row := func(stage, invocation, outcome, ref string, offset time.Duration) trace.Record {
				r := decisionTestRow(stage, "PreToolUse", timelineTestScope, "thread", invocation, invocation, testNow.Add(offset))
				r.Activity.Tool, r.Outcome = "Read", outcome
				r.EventType = "PreToolUse"
				r.Correlation.TurnID = "turn"
				r.Detail = map[string]any{"finding_ref": ref}
				return r
			}
			for _, ref := range []string{first, second} {
				finding := row(trace.StageDecisionFinding, "hold", "block", ref, 0)
				finding.Detail["decision_required"], finding.Detail["category"], finding.Detail["source"], finding.Detail["mode"] = true, "rule", "catalyst", "block"
				reason := trace.CaptureField("The glossary change needs review.", true, tc.reply != "agent_stopped")
				finding.Activity.Content = map[string]trace.ContentAvailability{"reason": reason.Availability()}
				finding.Detail["content"] = map[string]trace.ContentField{"reason": reason}
				rows = append(rows, finding, row(trace.StageDecisionNotice, "hold", "model", ref, time.Second),
					row(trace.StageDecisionResponse, "submission", tc.reply, ref, 2*time.Second))
			}
			hold := row("activity.governance", "hold", "deny", "", time.Second)
			hold.Activity.Governance = &trace.GovernanceEvidence{Source: "catalyst", Verdict: "deny", Applied: "deny", Emitted: true, Refused: true, WriteState: "complete"}
			hold.Activity.Execution = "prevented"
			rows = append(rows, hold)
			if tc.retry != "" {
				rows = append(rows, row(trace.StageDecisionRetry, "retry", tc.retry, tc.retryRef, 3*time.Second))
			}
			if tc.execution != "" {
				r := row("activity.local", "retry", "", "", 4*time.Second)
				r.EventType, r.Activity.Labels[trace.LabelHook], r.Activity.Execution = "ToolResult", "PostToolUse", tc.execution
				if tc.echo != "" {
					failure := row("activity.local", "retry", "", "", 4*time.Second)
					failure.EventType, failure.Activity.Labels[trace.LabelHook], failure.Activity.Execution = "ToolResult", "PostToolUseFailure", "failed"
					r.TS, r.Activity.Execution = r.TS.Add(time.Second), "succeeded"
					for record, text := range map[*trace.Record]string{&failure: failureText, &r: tc.echo} {
						field := trace.CaptureField(text, true, true)
						record.Activity.Content = map[string]trace.ContentAvailability{"output": field.Availability()}
						record.Detail = map[string]any{"content": map[string]trace.ContentField{"output": field}}
					}
					rows = append(rows, failure)
				}
				rows = append(rows, r)
			}
			appendDecisionRows(t, path, rows...)
			f.ingest(t)
			history, _, err := f.db.ReadDecisionHistory(t.Context(), testNow.Add(time.Minute), "")
			if err != nil || len(history) != 1 {
				t.Fatalf("decision history = %+v, %v", history, err)
			}
			wantFinal, wantStatus, wantVerdict := "", "blocked", "block"
			wantExecution := "not_observed"
			if tc.allowed {
				wantFinal, wantStatus, wantVerdict = "allow", "allowed", "allow"
				if tc.execution != "" {
					wantExecution = tc.execution
				}
			}
			wantInitialReason := "The glossary change needs review."
			if tc.reply == "agent_stopped" {
				wantInitialReason = "" // This review disabled content capture.
			}
			decision := history[0]
			if decision.FinalDecision != wantFinal || decision.Outcome != tc.reply || decision.Execution != wantExecution || decision.DecisionSource != "catalyst" || decision.InitialReason != wantInitialReason {
				t.Fatalf("decision = %+v", decision)
			}
			snapshot, list, err := f.db.ReadTimeline(t.Context(), f.src.TraceDir, timelineTestScope, "", timeline.Filters{Verdict: wantVerdict}, "", false)
			if err != nil || len(list.Items) != 1 || list.Page.Total != 1 {
				t.Fatalf("list = %+v, %v", list, err)
			}
			item := list.Items[0]
			blocked := 0
			for _, g := range list.Groups {
				if g.Summary != nil {
					blocked += g.Summary.Blocked
				}
			}
			if (blocked == 0) != tc.allowed {
				t.Fatalf("blocked count = %d", blocked)
			}
			detail, err := f.db.ReadActivity(t.Context(), f.src.TraceDir, timelineTestScope, snapshot.Encoded, item.ID, 512)
			if err != nil {
				t.Fatal(err)
			}
			for _, got := range []timeline.Item{item, detail.Item} {
				h := got.HoldOutcome
				if got.Status != wantStatus || got.Execution != "prevented" || len(got.Governance) == 0 || h == nil || h.Source != "catalyst" || h.FinalDecision != wantFinal || h.RetryExecution != wantExecution {
					t.Fatalf("projected item = %+v, hold = %+v", got, h)
				}
			}
			otherVerdict := "allow"
			if tc.allowed {
				_, observed, err := f.db.ReadTimeline(t.Context(), f.src.TraceDir, timelineTestScope, snapshot.Encoded, timeline.Filters{Verdict: "allow", Result: wantExecution}, "", false)
				if err != nil || observed.Page.Total != 1 {
					t.Fatalf("authorized retry result = %+v, %v", observed, err)
				}
				otherVerdict = "block"
			}
			_, other, err := f.db.ReadTimeline(t.Context(), f.src.TraceDir, timelineTestScope, snapshot.Encoded, timeline.Filters{Verdict: otherVerdict}, "", false)
			if err != nil || other.Page.Total != 0 {
				t.Fatalf("other verdict = %+v, %v", other, err)
			}
		})
	}
}
