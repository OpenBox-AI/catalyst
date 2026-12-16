package readindex

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func listHookLine(t *testing.T, kind, hook, invocation string, at time.Duration, mutate func(*trace.Record)) string {
	t.Helper()
	r := trace.ActivityRecord(kind, "hook", testNow.Add(at))
	r.TS, r.Provider, r.SessionRef, r.SessionID = testNow.Add(at), "claude-code", timelineTestScope, "same-native"
	r.HookInvocationID, r.Lane, r.Stage = invocation, "hook", "activity.local"
	r.Correlation = &trace.Correlation{TurnID: "turn", ThreadID: "thread"}
	r.Activity.Labels = map[string]string{trace.LabelHook: hook}
	if mutate != nil {
		mutate(&r)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// The snapshot check agrees with the list's own rules for every row it can
// judge from routing alone.
func TestTimelineListVisibleAgreesWithTheList(t *testing.T) {
	row := func(kind, source, lane, hook string, governed bool) trace.Record {
		r := trace.ActivityRecord(kind, source, testNow)
		r.Provider, r.SessionRef, r.Lane = "claude-code", timelineTestScope, lane
		if hook != "" {
			r.Activity.Labels = map[string]string{trace.LabelHook: hook}
		}
		if governed {
			r.Activity.Governance = &trace.GovernanceEvidence{Verdict: "ALLOW"}
		}
		return r
	}
	for name, tc := range map[string]struct {
		record  trace.Record
		visible bool
	}{
		"tool":                         {row("tool", "hook", "hook", "PreToolUse", false), true},
		"prompt":                       {row("prompt", "hook", "hook", "UserPromptSubmit", false), true},
		"stop review":                  {row("review", "openbox", "", "Stop", false), true},
		"ungoverned telemetry call":    {row("model", "model", "otel", "", false), false},
		"governed telemetry call":      {row("model", "model", "otel", "", true), true},
		"relay call":                   {row("model", "model", "proxy", "", false), true},
		"post tool batch":              {row("observation", "hook", "hook", "PostToolBatch", false), false},
		"cwd changed":                  {row("observation", "hook", "hook", "CwdChanged", false), false},
		"permission request":           {row("observation", "hook", "hook", "PermissionRequest", false), false},
		"subagent stop review":         {row("review", "hook", "hook", "SubagentStop", false), false},
		"subagent turn record":         {row("model", "hook", "hook", "SubagentStop", false), true},
		"unnamed observation":          {row("observation", "hook", "hook", "", false), false},
		"unknown observation hook":     {row("observation", "hook", "hook", "Notification", false), false},
		"governed unknown observation": {row("observation", "hook", "hook", "Notification", true), true},
		"session end":                  {row("lifecycle", "hook", "hook", "SessionEnd", false), false},
		"session start":                {row("lifecycle", "hook", "hook", "SessionStart", false), true},
		"message display":              {row("observation", "hook", "hook", "MessageDisplay", false), true},
		"instructions loaded":          {row("observation", "hook", "hook", "InstructionsLoaded", false), true},
		"config change":                {row("observation", "hook", "hook", "ConfigChange", false), true},
		"pre compact":                  {row("observation", "hook", "hook", "PreCompact", false), true},
		"prompt expansion":             {row("observation", "hook", "hook", "UserPromptExpansion", false), true},
		"permission denied":            {row("observation", "hook", "hook", "PermissionDenied", false), true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := timelineRoute(tc.record).listVisible(); got != tc.visible {
				t.Fatalf("listVisible = %v, want %v", got, tc.visible)
			}
		})
	}
}

// Only evidence the list can show reports new evidence to a polling client.
func TestTimelineSnapshotCheckCountsOnlyVisibleRows(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	appendFile(t, path, timelineLine(t, timelineTestScope, "one", "first"))
	f.ingest(t)
	s, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil {
		t.Fatal(err)
	}
	otel := trace.ActivityRecord("model", "model", testNow)
	otel.TS, otel.Provider, otel.SessionRef, otel.SessionID, otel.Lane, otel.RequestID = testNow, "claude-code", timelineTestScope, "same-native", "otel", "req"
	raw, _ := json.Marshal(otel)
	appendFile(t, path, string(raw)+"\n"+
		listHookLine(t, "observation", "PostToolBatch", "batch", time.Second, nil)+
		listHookLine(t, "observation", "CwdChanged", "cwd", 2*time.Second, nil))
	f.ingest(t)
	status, err := f.db.CheckSnapshot(ctx, timelineTestScope, s.Encoded)
	if err != nil || !status.Valid || status.HasNewEvidence {
		t.Fatalf("hidden rows reported new evidence: %+v %v", status, err)
	}
	appendFile(t, path, listHookLine(t, "tool", "PreToolUse", "tool", 3*time.Second, func(r *trace.Record) { r.Correlation.ToolCallID = "call" }))
	f.ingest(t)
	if status, err = f.db.CheckSnapshot(ctx, timelineTestScope, s.Encoded); err != nil || !status.HasNewEvidence {
		t.Fatalf("a visible row did not report new evidence: %+v %v", status, err)
	}
}

// Every activity the list names, as a line or as a conversation entry, opens
// in the detail through routing-only membership, including each Stop's reply.
func TestTimelineDetailOpensEveryListedActivity(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	reply := func(invocation, text string, at time.Duration) string {
		return listHookLine(t, "model", "Stop", invocation, at, func(r *trace.Record) {
			r.EventType = "TurnCompleted"
			field := trace.CaptureField(text, true, true)
			r.Activity.Content = map[string]trace.ContentAvailability{"output": field.Availability()}
			r.Detail = map[string]any{"content": map[string]trace.ContentField{"output": field}}
		})
	}
	var b strings.Builder
	b.WriteString(listHookLine(t, "prompt", "UserPromptSubmit", "prompt", 0, nil))
	for i, call := range []string{"a", "b", "c"} {
		b.WriteString(listHookLine(t, "tool", "PreToolUse", "pre-"+call, time.Duration(i+1)*time.Second, func(r *trace.Record) { r.Correlation.ToolCallID = call }))
		b.WriteString(listHookLine(t, "tool", "PostToolUse", "post-"+call, time.Duration(i+1)*time.Second+time.Millisecond, func(r *trace.Record) {
			r.Correlation.ToolCallID, r.Activity.Execution = call, "succeeded"
		}))
	}
	b.WriteString(reply("stop-1", "first reply", 10*time.Second))
	b.WriteString(listHookLine(t, "review", "Stop", "stop-1", 10*time.Second, func(r *trace.Record) {
		r.Activity.Source, r.Lane, r.Stage = "openbox", "", "activity.review"
		r.Activity.Labels[trace.LabelReviewOutcome], r.Activity.Labels[trace.LabelReviewFlagged] = "sent", "1"
	}))
	b.WriteString(reply("stop-2", "second reply", 20*time.Second))
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-a.jsonl"), b.String())
	f.ingest(t)
	snapshot, result, err := f.db.ReadTimeline(ctx, f.src.TraceDir, timelineTestScope, "", timeline.Filters{}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Page.Total != 3 || len(result.Groups) != 1 || len(result.Groups[0].Entries) != 3 {
		t.Fatalf("list = %+v", result)
	}
	ids := []string{}
	for _, item := range result.Items {
		ids = append(ids, item.ID)
	}
	for _, entry := range result.Groups[0].Entries {
		ids = append(ids, entry.ActivityID)
	}
	for _, id := range ids {
		detail, err := f.db.ReadActivity(ctx, f.src.TraceDir, timelineTestScope, snapshot.Encoded, id, 8192)
		if err != nil || detail.Item.ID != id || len(detail.Item.Conflicts) != 0 {
			t.Fatalf("detail %s: %+v %v", id, detail.Item, err)
		}
	}
}

// Rows that are no activity (a process's own start and exit records) can
// never be new evidence, so a snapshot check across only such rows answers
// without reading the session: here its read budget would not even hold it.
func TestTimelineSnapshotCheckSkipsTheSessionWhenNoActivityArrived(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	path := filepath.Join(f.src.TraceDir, "trace-a.jsonl")
	appendFile(t, path, timelineLine(t, timelineTestScope, "one", "first")+timelineLine(t, timelineTestScope, "two", "second"))
	f.ingest(t)
	s, err := f.db.ReadSnapshot(ctx, timelineTestScope, "")
	if err != nil {
		t.Fatal(err)
	}
	appendFile(t, path, fmt.Sprintf(`{"ts":%q,"pid":1,"proc":"index","stage":"proc.start"}`+"\n", testNow.Format(time.RFC3339Nano)))
	f.ingest(t)
	withTimelineRowBudget(t, 1)
	status, err := f.db.CheckSnapshot(ctx, timelineTestScope, s.Encoded)
	if err != nil || !status.Valid || status.HasNewEvidence {
		t.Fatalf("after a non-activity row: %+v %v", status, err)
	}
	// A new activity still needs the session read, and so its budget.
	appendFile(t, path, timelineLine(t, timelineTestScope, "three", "third"))
	f.ingest(t)
	if _, err := f.db.CheckSnapshot(ctx, timelineTestScope, s.Encoded); TimelineErrorCode(err) != "query_budget_exceeded" {
		t.Fatalf("after a new activity: %v, want the session read", err)
	}
}
