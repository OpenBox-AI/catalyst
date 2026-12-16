package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func labelledActivity(provider, hook string) TraceActivity {
	a := NewTraceActivity(provider, hook)
	a.SessionID, a.SessionRef = "native", "sref1_"+strings.Repeat("a", 64)
	return a
}

// The activity record carries the structural facts the mapper already
// allowlisted for core, under the timeline's label names, plus the hook that
// produced it. Nothing outside the per-hook allowlist becomes a label.
func TestActivityLabelsCopyAllowlistedHookMetadata(t *testing.T) {
	for _, tc := range []struct {
		hook string
		ev   client.DevEvent
		want map[string]string
	}{
		{"SessionStart", client.DevEvent{EventType: client.EventSessionStarted, Metadata: map[string]any{"source": "resume", "cwd": "/r", "model": "m"}},
			map[string]string{trace.LabelHook: "SessionStart", trace.LabelSessionSource: "resume"}},
		{"PreCompact", client.DevEvent{EventType: client.EventPreCompact, Metadata: map[string]any{"trigger": "auto", "prompt_id": "p-1"}},
			map[string]string{trace.LabelHook: "PreCompact", trace.LabelTrigger: "auto", trace.LabelPromptID: "p-1"}},
		{"ConfigChange", client.DevEvent{EventType: client.EventConfigChange, Metadata: map[string]any{"source": "user_settings", "file_path": "/home/dev/.claude/settings.json"}},
			map[string]string{trace.LabelHook: "ConfigChange", trace.LabelSettingsFile: "/home/dev/.claude/settings.json", trace.LabelConfigSource: "user_settings"}},
		{"InstructionsLoaded", client.DevEvent{EventType: client.EventInstructionsLoaded, Metadata: map[string]any{
			"file_path": "/repo/My Docs/CLAUDE.md", "memory_type": "Project", "load_reason": "session_start",
			"trigger_file_path": "a.go", "parent_file_path": "b.go", "globs": []string{"*.go"}}},
			map[string]string{trace.LabelHook: "InstructionsLoaded", trace.LabelSettingsFile: "/repo/My Docs/CLAUDE.md", trace.LabelMemoryType: "Project", trace.LabelLoadReason: "session_start"}},
		{"UserPromptExpansion", client.DevEvent{EventType: client.EventUserPromptExpansion, Metadata: map[string]any{
			"command_name": "/ak-cook", "expansion_type": "slash_command", "command_source": "user", "prompt_id": "p-2"}},
			map[string]string{trace.LabelHook: "UserPromptExpansion", trace.LabelCommandName: "ak-cook", trace.LabelPromptID: "p-2"}},
		{"MessageDisplay", client.DevEvent{EventType: client.EventMessageDisplay, Metadata: map[string]any{"turn_id": "t", "message_id": "m", "prompt_id": "p-3", "final": true}},
			map[string]string{trace.LabelHook: "MessageDisplay", trace.LabelPromptID: "p-3"}},
		{"Notification", client.DevEvent{EventType: client.EventNotification, Metadata: map[string]any{"notification_type": "idle", "notification_title": "free text"}},
			map[string]string{trace.LabelHook: "Notification"}},
	} {
		t.Run(tc.hook, func(t *testing.T) {
			a := labelledActivity("claude-code", tc.hook)
			tc.ev.SessionID = "native"
			r := EventActivity(WithTraceActivity(context.Background(), a), tc.ev, "hook", true)
			if !reflect.DeepEqual(r.Activity.Labels, tc.want) {
				t.Fatalf("labels = %v, want %v", r.Activity.Labels, tc.want)
			}
			if lane := EventActivity(context.Background(), tc.ev, "otel", true); len(lane.Activity.Labels) != 0 {
				t.Fatalf("a model lane record took hook labels: %v", lane.Activity.Labels)
			}
		})
	}
}

// A value that is not a bounded single-line string is never a label.
func TestActivityLabelsRefuseUnboundedValues(t *testing.T) {
	a := labelledActivity("claude-code", "ConfigChange")
	ev := client.DevEvent{SessionID: "native", EventType: client.EventConfigChange, Metadata: map[string]any{
		"source": 7, "file_path": "settings\n.json", "prompt_id": strings.Repeat("p", 513)}}
	r := EventActivity(WithTraceActivity(context.Background(), a), ev, "hook", true)
	if want := map[string]string{trace.LabelHook: "ConfigChange"}; !reflect.DeepEqual(r.Activity.Labels, want) {
		t.Fatalf("labels = %v, want %v", r.Activity.Labels, want)
	}
}

// Another adapter's SessionStart reaches the same label through the shared
// metadata builder, with no adapter change.
func TestActivityLabelsCodexSessionStartSource(t *testing.T) {
	a := labelledActivity("codex", "SessionStart")
	ev := client.DevEvent{SessionID: "native", EventType: client.EventSessionStarted,
		Metadata: SessionStartMetadata("codex", "resume", map[string]bool{"startup": true, "resume": true}, "gpt", "/r", "", nil)}
	r := EventActivity(WithTraceActivity(context.Background(), a), ev, "hook", true)
	if r.Activity.Labels[trace.LabelSessionSource] != "resume" || r.Activity.Labels[trace.LabelHook] != "SessionStart" {
		t.Fatalf("codex labels = %v", r.Activity.Labels)
	}
}

// Every record a hook invocation writes names its hook, so a reader can
// title it without the mapped event.
func TestActivityRecordsNameTheirHook(t *testing.T) {
	a := labelledActivity("claude-code", "PreCompact")
	for _, r := range []trace.Record{
		a.Record(trace.Record{Stage: "activity.observed"}),
		a.Record(trace.ActivityRecord("review", "openbox", time.Time{})),
	} {
		if r.Activity == nil || r.Activity.Labels[trace.LabelHook] != "PreCompact" {
			t.Fatalf("%s labels = %+v", r.Stage, r.Activity)
		}
	}
}

func TestLocalTextIsCaptureGatedAndLocal(t *testing.T) {
	for _, tc := range []struct {
		name, capture string
		scoped        bool
		withheld      bool
		private       bool
		want          string
	}{
		{name: "captured", capture: "1", scoped: true, want: "captured"},
		{name: "capture off", capture: "0", scoped: true, want: "capture_disabled"},
		{name: "withheld", capture: "1", scoped: true, withheld: true, want: "not_recorded"},
		{name: "invocation private", capture: "1", scoped: true, private: true, want: "not_recorded"},
		{name: "unscoped", capture: "1", want: "not_recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(devconfig.EnvContentCapture, tc.capture)
			read := timelineTrace(t)
			a := labelledActivity("claude-code", "MessageDisplay")
			a.Correlation.TurnID = "p-9"
			if !tc.scoped {
				a.SessionRef = ""
			}
			a.ContentPrivate = tc.private
			redact := func(s string) string { return strings.ReplaceAll(s, "canary-secret", "[redacted]") }
			a.LocalText(redact, LocalTextField{Name: trace.ContentMessage, Value: "Claude says canary-secret", Withheld: tc.withheld})
			rows := reviewRecords(read(), "activity.facts")
			if len(rows) != 1 {
				t.Fatalf("facts records = %d", len(rows))
			}
			r := rows[0]
			if r.HookInvocationID != a.InvocationID || r.Activity.Labels[trace.LabelHook] != "MessageDisplay" || r.Activity.Labels[trace.LabelPromptID] != "p-9" {
				t.Fatalf("facts identity: invocation=%q labels=%v", r.HookInvocationID, r.Activity.Labels)
			}
			if got := r.Activity.Content[trace.ContentMessage].State; got != tc.want {
				t.Fatalf("message state = %q, want %q", got, tc.want)
			}
			raw, _ := json.Marshal(r)
			if strings.Contains(string(raw), "canary-secret") {
				t.Fatal("the adapter's redactor did not run first")
			}
			if (tc.want == "captured") != strings.Contains(string(raw), "Claude says [redacted]") {
				t.Fatalf("captured text presence wrong: %s", raw)
			}
		})
	}
}

func TestLocalTextWithNothingToSayWritesNothing(t *testing.T) {
	read := timelineTrace(t)
	a := labelledActivity("claude-code", "SessionStart")
	a.LocalText(nil, LocalTextField{Name: trace.ContentSessionTitle})
	a.LocalText(nil)
	if rows := reviewRecords(read(), "activity.facts"); len(rows) != 0 {
		t.Fatalf("empty text wrote %d records", len(rows))
	}
}

func TestPrivateTurnMarkerIsPerSessionAndCleared(t *testing.T) {
	c := TurnCursor{Dir: t.TempDir()}
	if c.PrivateTurn("s1", "p1") {
		t.Fatal("unknown turn read as private")
	}
	if err := c.MarkPrivateTurn("s1", "p1"); err != nil {
		t.Fatal(err)
	}
	if !c.PrivateTurn("s1", "p1") || c.PrivateTurn("s1", "p2") || c.PrivateTurn("s2", "p1") {
		t.Fatal("private marker crossed turns or sessions")
	}
	if c.Read("s1", "") != (TurnPos{}) {
		t.Fatal("private marker read as a turn cursor")
	}
	if err := c.MarkPrivateTurn("s1", ""); err != nil || c.PrivateTurn("s1", "") {
		t.Fatal("a turn with no id was marked")
	}
	c.ClearSession("s1")
	if c.PrivateTurn("s1", "p1") {
		t.Fatal("session end kept the private marker")
	}
}

func reviewWithActivity(t *testing.T, scope constraints.Scope, ev StopEvent) (trace.Record, string) {
	t.Helper()
	read := timelineTrace(t)
	a := NewTraceActivity(scope.Provider, "Stop").WithScope(scope)
	var out bytes.Buffer
	EndOfRunReview(WithTraceActivity(context.Background(), a), log.New(io.Discard, "", 0), &out, ev)
	rows := reviewRecords(read(), "activity.review")
	if len(rows) != 1 {
		t.Fatalf("review records = %d", len(rows))
	}
	return rows[0], out.String()
}

func TestReviewSentRecordsTheQuestionAndOutcome(t *testing.T) {
	_, scope := driftSession(t, "review-question", devconfig.LocalActionBlock)
	t.Setenv(devconfig.EnvContentCapture, "1")
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	r, out := reviewWithActivity(t, scope, StopEvent{Scope: scope, Hook: "Stop", CaptureContent: true})
	want := map[string]string{trace.LabelHook: "Stop", trace.LabelReviewOutcome: "sent", trace.LabelReviewFlagged: "1"}
	if !reflect.DeepEqual(r.Activity.Labels, want) {
		t.Fatalf("labels = %v, want %v", r.Activity.Labels, want)
	}
	content := r.Detail["content"].(map[string]any)
	question, _ := content[trace.ContentQuestion].(map[string]any)
	if question["state"] != "captured" || question["value"] != blockReason(t, out) {
		t.Fatalf("question = %v, want the review line's reason", question)
	}
	if _, ok := content["changed"]; ok {
		t.Fatal("an empty changed list was recorded")
	}
	if _, ok := r.Activity.Content["changed"]; ok {
		t.Fatal("an empty changed list has availability")
	}
	if r.Activity.Content["files"].State != "captured" {
		t.Fatalf("files = %+v", r.Activity.Content["files"])
	}
}

func TestReviewQuestionFollowsTheStatementGate(t *testing.T) {
	_, scope := driftSession(t, "review-question-off", devconfig.LocalActionBlock)
	t.Setenv(devconfig.EnvContentCapture, "1")
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	r, _ := reviewWithActivity(t, scope, StopEvent{Scope: scope, Hook: "Stop", CaptureContent: false})
	if got := r.Activity.Content[trace.ContentQuestion].State; got != "capture_disabled" {
		t.Fatalf("question state = %q", got)
	}
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), ReviewInstruction) {
		t.Fatal("the question escaped capture")
	}
}

func TestReviewSkippedRecordsReasonAndFlaggedCount(t *testing.T) {
	_, scope := driftSession(t, "review-skipped-labels", devconfig.LocalActionBlock)
	t.Setenv(devconfig.EnvContentCapture, "1")
	flagRun(t, scope,
		constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea},
		constraints.FlaggedChange{Path: "src/api/b.ts", Kind: constraints.SignalOutsideArea})
	r, out := reviewWithActivity(t, scope, StopEvent{Scope: scope, Hook: "Stop", StopHookActive: true, CaptureContent: true})
	if out != "" {
		t.Fatalf("a skipped review wrote %q", out)
	}
	want := map[string]string{trace.LabelHook: "Stop", trace.LabelReviewOutcome: "skipped",
		trace.LabelReviewReason: "stop_hook_active", trace.LabelReviewFlagged: "2"}
	if !reflect.DeepEqual(r.Activity.Labels, want) {
		t.Fatalf("labels = %v, want %v", r.Activity.Labels, want)
	}
	for _, name := range []string{"files", "changed", trace.ContentQuestion, "statement"} {
		if _, ok := r.Activity.Content[name]; ok {
			t.Fatalf("skipped review recorded %s", name)
		}
	}
	raw, _ := json.Marshal(r.Detail)
	if strings.Contains(string(raw), "null") {
		t.Fatalf("detail still writes null: %s", raw)
	}
}

func TestReviewDoneRecordsWhatChanged(t *testing.T) {
	_, scope := driftSession(t, "review-done-labels", devconfig.LocalActionBlock)
	t.Setenv(devconfig.EnvContentCapture, "1")
	flagRun(t, scope, constraints.FlaggedChange{Path: "src/api/a.ts", Kind: constraints.SignalOutsideArea})
	if wrote, _ := stopHook(t, scope, "Stop", false, "", true); !wrote {
		t.Fatal("review not sent")
	}
	r, _ := reviewWithActivity(t, scope, StopEvent{Scope: scope, Hook: "Stop", StopHookActive: true, LastAssistantMessage: "kept it", CaptureContent: true})
	if r.Activity.Labels[trace.LabelReviewOutcome] != "done" || r.Activity.Labels[trace.LabelReviewFlagged] != "1" {
		t.Fatalf("labels = %v", r.Activity.Labels)
	}
	if _, ok := r.Activity.Content[trace.ContentQuestion]; ok {
		t.Fatal("a done review recorded a question")
	}
	if r.Activity.Content["statement"].State != "captured" || r.Activity.Content["files"].State != "captured" {
		t.Fatalf("done content = %+v", r.Activity.Content)
	}
}
