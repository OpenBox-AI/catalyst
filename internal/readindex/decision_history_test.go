package readindex

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func appendDecisionRows(t *testing.T, path string, records ...trace.Record) {
	t.Helper()
	var lines strings.Builder
	for _, rec := range records {
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		lines.Write(b)
		lines.WriteByte('\n')
	}
	appendFile(t, path, lines.String())
}

func decisionTestRow(stage, hook, scope, thread, tool, id string, at time.Time) trace.Record {
	kind := "tool"
	if hook == "PermissionDenied" {
		kind = "observation"
	}
	if hook == "Stop" {
		kind = "review"
	}
	rec := trace.ActivityRecord(kind, "hook", at)
	rec.TS, rec.Stage = at, stage
	rec.SessionRef, rec.SessionID, rec.Provider = scope, "native", "claude-code"
	rec.HookInvocationID = id
	rec.Activity.Labels = map[string]string{trace.LabelHook: hook}
	rec.Correlation = &trace.Correlation{ThreadID: thread, ToolCallID: tool}
	return rec
}

func TestDesktopHistoryReadsNativeStorePath(t *testing.T) {
	home := filepath.Join(t.TempDir(), "Profile #1 %23")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sources := Sources{TraceDir: filepath.Join(home, "trace")}
	finding := decisionTestRow(trace.StageDecisionFinding, "PreToolUse", timelineTestScope, "thread", "tool", "invocation", testNow)
	finding.Outcome = "warn"
	finding.Detail = map[string]any{"finding_ref": "F-native", "category": "rule", "mode": "warn"}
	appendDecisionRows(t, filepath.Join(sources.TraceDir, "trace-native.jsonl"), finding)
	if _, err := db.Ingest(sources, testNow); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(Path(home)); err != nil {
		t.Fatalf("store at the native path: %v", err)
	}
	snapshot, err := db.ReadSnapshot(t.Context(), timelineTestScope, "")
	if err != nil || len(snapshot.Rows) != 1 {
		t.Fatalf("timeline snapshot = %+v, error = %v", snapshot, err)
	}
	decisions, _, err := db.ReadDecisionHistory(t.Context(), testNow, "")
	if err != nil || len(decisions) != 1 || decisions[0].Ref != "F-native" {
		t.Fatalf("decision history = %+v, error = %v", decisions, err)
	}
}

func TestWarnDecisionHistoryUsesOnlyTheAdmittedRetry(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.src.TraceDir, "trace-warn.jsonl")
	at := testNow.Add(-time.Minute)
	row := func(ref, stage, hook, outcome, tool, thread string, after time.Duration) trace.Record {
		r := decisionTestRow(stage, hook, timelineTestScope, thread, tool, ref+stage, at.Add(after))
		r.Outcome = outcome
		r.Detail = map[string]any{"finding_ref": ref}
		return r
	}
	for _, tc := range []struct{ ref, answer, retry, execution string }{
		{"W-run", "agent_proceed_once", "retry-run", "succeeded"},
		{"W-stop", "agent_stopped", "", "succeeded"},
		{"W-stopped-unconfirmed", "agent_stopped", "", "not_observed"},
		{"W-unused", "agent_proceed_once", "", "not_observed"},
		{"W-no-terminal", "agent_proceed_once", "retry-no-terminal", "not_observed"},
		{"W-other-thread", "agent_proceed_once", "retry-other", "not_observed"},
		{"W-denied", "agent_proceed_once", "retry-denied", "prevented"},
		{"W-silent", "agent_false_positive", "", ""},
	} {
		original := "held-" + tc.ref
		finding := row(tc.ref, trace.StageDecisionFinding, "PreToolUse", "warn", original, "thread", 0)
		finding.Detail["category"], finding.Detail["mode"], finding.Detail["decision_required"] = "rule", "warn", true
		notice := row(tc.ref, trace.StageDecisionNotice, "PreToolUse", "model", original, "thread", time.Second)
		answer := row(tc.ref, trace.StageDecisionResponse, "PreToolUse", tc.answer, "answer", "thread", 2*time.Second)
		reason := trace.CaptureField("Disposable test marker.", true, tc.ref != "W-stop")
		answer.Activity.Content = map[string]trace.ContentAvailability{"reason": reason.Availability()}
		answer.Detail["content"] = map[string]trace.ContentField{"reason": reason}
		originalResult := row(tc.ref, "activity.local", "PostToolUse", "", original, "thread", 4*time.Second)
		originalResult.EventType, originalResult.Activity.Execution = "ToolResult", "succeeded"
		appendDecisionRows(t, path, finding, notice, answer)
		if tc.ref != "W-stopped-unconfirmed" {
			appendDecisionRows(t, path, originalResult)
		}
		if tc.retry != "" {
			retry := row(tc.ref, trace.StageDecisionRetry, "PreToolUse", "admitted", tc.retry, "thread", 3*time.Second)
			terminal := row(tc.ref, "activity.local", "PostToolUse", "", tc.retry, "thread", 4*time.Second)
			terminal.EventType, terminal.Activity.Execution = "ToolResult", "succeeded"
			if tc.ref == "W-other-thread" {
				terminal.Correlation.ThreadID = "other-thread"
			}
			if tc.ref == "W-denied" {
				terminal = row(tc.ref, "activity.local", "PermissionDenied", "", tc.retry, "thread", 4*time.Second)
				terminal.EventType = "PermissionDenied"
			}
			appendDecisionRows(t, path, retry)
			if tc.ref != "W-no-terminal" {
				appendDecisionRows(t, path, terminal)
			}
		}
	}
	f.ingest(t)
	decisions, _, err := f.db.ReadDecisionHistory(context.Background(), testNow, "")
	if err != nil {
		t.Fatal(err)
	}
	byRef := make(map[string]FindingDecision)
	for _, d := range decisions {
		byRef[d.Ref] = d
	}
	for ref, want := range map[string]string{
		"W-run": "succeeded", "W-stop": "succeeded", "W-stopped-unconfirmed": "not_observed", "W-no-terminal": "not_observed", "W-unused": "not_observed",
		"W-other-thread": "not_observed", "W-denied": "prevented", "W-silent": "",
	} {
		if got, ok := byRef[ref]; !ok || got.Execution != want {
			t.Errorf("%s = %+v, want execution %q", ref, got, want)
		}
	}
	if d := byRef["W-run"]; d.Outcome != "agent_proceed_once" || d.Actor != "agent" || d.Reason != "Disposable test marker." {
		t.Errorf("recorded response = %+v", d)
	}
	if d := byRef["W-stop"]; d.Outcome != "agent_stopped" || d.Reason != "" {
		t.Errorf("capture-withheld response = %+v", d)
	}
	if d := byRef["W-silent"]; d.Outcome != "" {
		t.Errorf("passive reply was treated as a decision: %+v", d)
	}
}

func TestDecisionHistoryCorrelatesOnlyScopedEvidence(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	at := testNow.Add(-time.Minute)
	scope := timelineTestScope
	otherScope := "sref1_" + strings.Repeat("b", 64)
	finding := func(ref, kind, tool string) trace.Record {
		rec := decisionTestRow(trace.StageDecisionFinding, "PreToolUse", scope, "thread", tool, ref, at)
		rec.Outcome = "warn"
		rec.Detail = map[string]any{"finding_ref": ref, "category": kind, "mode": "warn", "rule_id": "demo-check"}
		return rec
	}
	notice := func(ref, outcome string) trace.Record {
		rec := decisionTestRow(trace.StageDecisionNotice, "PreToolUse", scope, "thread", "", "notice-"+ref, at.Add(time.Second))
		if ref == "F-goal" {
			// A native writer can record its successful delivery before the
			// wrapping callback writes the finding on the same invocation.
			rec.HookInvocationID, rec.TS = ref, at.Add(-time.Nanosecond)
		}
		rec.Outcome = outcome
		rec.Detail = map[string]any{"finding_ref": ref}
		return rec
	}
	reply := func(ref, outcome, scope, thread string, captured bool) trace.Record {
		rec := decisionTestRow(trace.StageDecisionResponse, "Stop", scope, thread, "", "reply-"+ref+thread, at.Add(5*time.Second))
		rec.Outcome = outcome
		reason := "  An example\u202e  fixture. "
		field := trace.CaptureField(reason, true, captured)
		rec.Activity.Content = map[string]trace.ContentAvailability{"reason": field.Availability()}
		rec.Detail = map[string]any{"finding_ref": ref, "content": map[string]trace.ContentField{"reason": field}}
		return rec
	}
	result := func(tool, hook, outcome string) trace.Record {
		rec := decisionTestRow("activity.local", hook, scope, "thread", tool, "result-"+tool+hook, at.Add(2*time.Second))
		rec.Activity.Execution = outcome
		rec.EventType = "ToolResult"
		if hook == "PermissionDenied" {
			rec.EventType = hook
			field := trace.CaptureField("The permission classifier denied the tool.", true, true)
			rec.Activity.Content = map[string]trace.ContentAvailability{"reason": field.Availability()}
			rec.Detail = map[string]any{"content": map[string]trace.ContentField{"reason": field}}
		}
		return rec
	}
	appendDecisionRows(t, path,
		finding("F-security", "security", "shared"),
		finding("F-security", "security", "shared"), // Journal retry.
		finding("F-rule", "rule", "shared"),         // Same action, distinct finding.
		finding("F-goal", "goal", ""),
		finding("F-constraint", "constraint", "denied"),
		finding("F-unknown", "security", "never-observed"),
		finding("F-failed", "security", "failed"),
		finding("F-unreported", "security", "unreported"),
		notice("F-security", "model"),
		notice("F-rule", "developer"),
		notice("F-goal", "model"),
		notice("F-constraint", "model"),
		notice("F-unknown", "model"),
		notice("F-failed", "model"),
		reply("F-security", "agent_false_positive", scope, "thread", true),
		reply("F-rule", "agent_false_positive", scope, "thread", true),
		reply("F-unknown", "agent_false_positive", scope, "other-thread", true),
		reply("F-unknown", "agent_false_positive", otherScope, "thread", true),
		reply("F-nonexistent", "agent_false_positive", scope, "thread", true),
		reply("F-goal", "agent_changed_course", scope, "thread", false),
		result("shared", "PostToolUse", "succeeded"),
		result("denied", "PermissionDenied", ""),
		reply("F-unreported", "agent_false_positive", scope, "thread", true),
		result("failed", "PostToolUseFailure", "failed"),
		result("unreported", "PostToolUse", "succeeded"),
	)
	f.ingest(t)

	ctx := context.Background()
	decisions, frozen, err := f.db.ReadDecisionHistory(ctx, testNow, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 7 || frozen == "" {
		t.Fatalf("history = %+v, snapshot = %q", decisions, frozen)
	}
	got := map[string]FindingDecision{}
	for _, d := range decisions {
		got[d.Ref] = d
	}
	if d := got["F-security"]; d.Outcome != "agent_false_positive" || d.Actor != "agent" || d.Reason != "An example fixture." ||
		d.Execution != "succeeded" || d.RuleID != "demo-check" {
		t.Fatalf("false positive = %+v", d)
	}
	if d := got["F-rule"]; d.Outcome != "" || d.Actor != "" || d.Reason != "" ||
		!d.ResolvedAt.IsZero() || d.Execution != "succeeded" {
		t.Fatalf("advisory execution should have evidence without a decision: %+v", d)
	}
	if d := got["F-goal"]; d.Outcome != "agent_changed_course" || d.Actor != "agent" || d.Reason != "" || d.Execution != "" {
		t.Fatalf("changed course = %+v", d)
	}
	if d := got["F-constraint"]; d.Outcome != "harness_denied" || d.Actor != "harness" || d.Execution != "prevented" || d.Reason != "The permission classifier denied the tool." {
		t.Fatalf("native denial = %+v", d)
	}
	if d := got["F-unknown"]; d.Outcome != "" || d.Execution != "" || d.Actor != "" {
		t.Fatalf("missing evidence = %+v", d)
	}
	if d := got["F-failed"]; d.Outcome != "" || d.Execution != "failed" || d.Actor != "" {
		t.Fatalf("failed execution is supporting evidence only = %+v", d)
	}
	if d := got["F-unreported"]; d.Outcome != "" || d.Actor != "" || d.Reason != "" {
		t.Fatalf("unreported notice attributed a decision = %+v", d)
	}
	links, err := f.db.DecisionActivityIDs(ctx, frozen, map[string]FindingDecision{"security": got["F-security"], "rule": got["F-rule"]})
	if err != nil || links["security"] == "" || links["security"] != links["rule"] {
		t.Fatalf("activity links = %+v, %v", links, err)
	}
	s, err := f.db.ReadSnapshot(ctx, scope, "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.db.ReadActivity(ctx, f.src.TraceDir, scope, s.Encoded, links["security"], 512)
	if err != nil || a.Item.ID != links["security"] {
		t.Fatalf("linked activity = %+v, %v", a.Item, err)
	}

	// A late record with an earlier event timestamp still cannot change the
	// page snapshot; a refresh can pick it up.
	appendDecisionRows(t, path, reply("F-unknown", "agent_changed_course", scope, "thread", true))
	f.ingest(t)
	old, token, err := f.db.ReadDecisionHistory(ctx, testNow, frozen)
	if err != nil || token != frozen {
		t.Fatalf("frozen history: %q, %v", token, err)
	}
	for _, d := range old {
		if d.Ref == "F-unknown" && d.Outcome != "" {
			t.Fatalf("late evidence entered frozen history: %+v", d)
		}
	}
	newer, _, err := f.db.ReadDecisionHistory(ctx, testNow, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range newer {
		if d.Ref == "F-unknown" && d.Outcome == "agent_changed_course" {
			return
		}
	}
	t.Fatalf("late evidence not visible after refresh: %+v", newer)
}

func TestDecisionHistoryQueriesUseNarrowIndexes(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		index, query string
		args         []any
	}{
		{"hook_records_ran", decisionRecordsSQL, []any{testNow.UnixNano(), 0, 100, 100}},
		{"trace_scope", decisionCandidatesSQL, []any{timelineTestScope, 0, 100, testNow.UnixNano(), 100, 100}},
	} {
		rows, err := f.db.sql.Query("EXPLAIN QUERY PLAN "+tc.query, tc.args...)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			found = found || strings.Contains(detail, tc.index)
		}
		err = rows.Err()
		rows.Close()
		if err != nil || !found {
			t.Fatalf("history query does not use %s: %v", tc.index, err)
		}
	}
}

func TestDecisionHistoryWalksMultipleIndexedBatches(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.src.TraceDir, "trace-many.jsonl")
	for i := range decisionHistoryBatch + 7 {
		id := fmt.Sprintf("F-fixture-%d", i)
		rec := decisionTestRow(trace.StageDecisionFinding, "Stop", timelineTestScope, "thread", "", id, testNow.Add(-time.Minute))
		rec.Outcome = "warn"
		rec.Detail = map[string]any{"finding_ref": id, "category": "goal", "mode": "warn"}
		appendDecisionRows(t, path, rec)
	}
	f.ingest(t)
	got, _, err := f.db.ReadDecisionHistory(context.Background(), testNow, "")
	if err != nil || len(got) != decisionHistoryBatch+7 {
		t.Fatalf("indexed batches = %d, %v", len(got), err)
	}
}
