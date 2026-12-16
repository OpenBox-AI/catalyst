package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// An activity's detail lists the interruptions the checks issued in the hook
// process that wrote it, near it in time, and says which were marked wrong; a
// check that fired in another process or long before is not its own.
func TestTimelineActivityListsItsOccurrences(t *testing.T) {
	isolateHome(t)
	previousNow := timelineNow
	timelineNow = func() time.Time { return time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { timelineNow = previousNow })
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "trace")
	if err = os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBOX_TRACE_DIR", dir)
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))

	at := time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)
	activity := trace.ActivityRecord("tool", "hook", at)
	activity.TS, activity.PID = at, 4242
	activity.Provider, activity.SessionRef, activity.SessionID = "claude-code", timelineTestRef, "native"
	activity.HookInvocationID = "inv"
	activity.Correlation = &trace.Correlation{ToolCallID: "call", ThreadID: "thread", TurnID: "turn"}
	activity.Activity.Tool, activity.Activity.Execution = "Bash", "result_received"
	writeTimelineCLI(t, dir, activity, false)

	occurrence := func(id, rule, action string, pid int, ts time.Time) trace.Record {
		r := trace.Record{TS: ts, PID: pid, Provider: "claude-code", SessionID: "native", SessionRef: timelineTestRef,
			Stage: constraints.StageCheckOccurrence, Outcome: action,
			Detail: map[string]any{"occurrence_id": id, "check": "safety", "rule": rule, "grade": "proven", "coverage": "complete", "checkpoint": "pre_tool"}}
		return r
	}
	writeTimelineCLI(t, dir, occurrence("own-block", "dangerous_commands/git-checkout-discard", "block", 4242, at.Add(time.Second)), true)
	writeTimelineCLI(t, dir, occurrence("own-observation", "dangerous_commands/git-checkout-discard", "", 4242, at.Add(time.Second)), true)
	writeTimelineCLI(t, dir, occurrence("other-process", "dangerous_commands/git-checkout-discard", "block", 9999, at.Add(time.Second)), true)
	writeTimelineCLI(t, dir, occurrence("hours-later", "dangerous_commands/git-checkout-discard", "block", 4242, at.Add(3*time.Hour)), true)
	label := trace.Record{TS: at.Add(26 * time.Hour), PID: 7, Stage: trace.StageCheckLabel, Outcome: constraints.LabelFalse, Provider: "claude-code",
		Detail: map[string]any{"check": "safety", "rule": "dangerous_commands/git-checkout-discard", "answer": "wrong", "label": "false", "occurrence_id": "own-block"}}
	writeTimelineCLI(t, dir, label, true)

	_, list, _ := timelineCLI(t, "")
	items := list["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %v", items)
	}
	id := items[0].(map[string]any)["activity_id"].(string)
	code, detail, out := timelineCLI(t, "", "--snapshot", list["snapshot"].(string), "--activity-id", id)
	if code != exitOK {
		t.Fatalf("detail: %d %s", code, out)
	}
	got, _ := detail["occurrences"].([]any)
	if len(got) != 1 {
		t.Fatalf("occurrences = %v", detail["occurrences"])
	}
	o := got[0].(map[string]any)
	if o["occurrence_id"] != "own-block" || o["action"] != "block" || o["marked_wrong"] != true || !strings.HasPrefix(o["rule"].(string), "dangerous_commands/") {
		t.Fatalf("occurrence = %v", o)
	}
}
