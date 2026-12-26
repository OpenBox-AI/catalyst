package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/gatewayemit"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/gateway"
	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

var conversationAt = time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)

// conversationRecord is one hook record as the adapters write it: the hook
// label on every record and the native turn id as the prompt_id label.
func conversationRecord(kind, hook, invocation, turn string, offset time.Duration, labels ...string) trace.Record {
	at := conversationAt.Add(offset)
	r := trace.ActivityRecord(kind, "hook", at)
	r.TS, r.Stage, r.Lane = at, "activity.local", "hook"
	r.Provider, r.SessionRef, r.SessionID, r.HookInvocationID = "claude-code", timelineTestRef, "native", invocation
	r.Correlation = &trace.Correlation{TurnID: turn, ThreadID: "native"}
	r.Activity.Execution = "unreported"
	r.Activity.Labels = map[string]string{trace.LabelHook: hook}
	if turn != "" {
		r.Activity.Labels[trace.LabelPromptID] = turn
	}
	for i := 0; i+1 < len(labels); i += 2 {
		r.Activity.Labels[labels[i]] = labels[i+1]
	}
	return r
}

func withText(r trace.Record, pairs ...string) trace.Record {
	fields := map[string]trace.ContentField{}
	r.Activity.Content = map[string]trace.ContentAvailability{}
	for i := 0; i+1 < len(pairs); i += 2 {
		field := trace.CaptureField(pairs[i+1], true, true)
		fields[pairs[i]], r.Activity.Content[pairs[i]] = field, field.Availability()
	}
	r.Detail = map[string]any{"content": fields}
	return r
}

var allowed = &trace.GovernanceEvidence{Verdict: "ALLOW", Source: "local", Applied: "allow", WriteState: "empty"}

func conversationRecords() []trace.Record {
	sec := time.Second
	prompt := withText(conversationRecord("prompt", "UserPromptSubmit", "prompt-1", "turn-1", 0), "prompt", "/review the auth change")
	prompt.Activity.Governance = allowed
	goal := withText(conversationRecord("goal", "", "", "turn-1", sec), "goal", "Review the auth change safely", "prompt", "/review the auth change")
	goal.Activity.Source, goal.Stage, goal.Lane = "inference", "activity.goal", ""
	bash := conversationRecord("tool", "PostToolUse", "tool-1", "turn-1", 2*sec)
	bash.Correlation.ToolCallID, bash.Activity.Tool, bash.Activity.Execution, bash.Activity.Governance = "call-1", "Bash", "succeeded", allowed
	edit := conversationRecord("tool", "PostToolUse", "tool-2", "turn-1", 3*sec)
	edit.Correlation.ToolCallID, edit.Activity.Tool, edit.Activity.Execution, edit.Activity.Governance = "call-2", "Edit", "failed", allowed
	otel := trace.ActivityRecord("model", "model", conversationAt.Add(2500*time.Millisecond))
	otel.TS, otel.Lane, otel.Provider, otel.SessionRef, otel.SessionID, otel.RequestID = otel.OccurredAt, "otel", "claude-code", timelineTestRef, "native", "req_1"
	otel.Activity.Model, otel.Activity.Execution = "claude-opus-5-5", "unreported"
	reply := func(invocation, text string, offset time.Duration) trace.Record {
		r := withText(conversationRecord("model", "Stop", invocation, "turn-1", offset), "output", text)
		r.EventType, r.Activity.Model = "TurnCompleted", "claude-opus-5-5"
		return r
	}
	review := func(invocation, turn, outcome, flagged string, offset time.Duration, labels ...string) trace.Record {
		r := conversationRecord("review", "Stop", invocation, turn, offset, append([]string{trace.LabelReviewOutcome, outcome, trace.LabelReviewFlagged, flagged}, labels...)...)
		r.Activity.Source, r.Activity.Execution, r.Stage, r.Lane = "openbox", "", "activity.review", ""
		return r
	}
	sent := withText(review("stop-1", "turn-1", "sent", "2", 10*sec), trace.ContentQuestion, "Why was auth.go changed?")
	sent.Activity.Governance = &trace.GovernanceEvidence{Verdict: "review", Source: "local_constraints", Applied: "block", Emitted: true, Refused: true, WriteState: "complete"}
	injected := withText(conversationRecord("prompt", "UserPromptSubmit", "prompt-2", "turn-2", 40*sec), "prompt", "<task-notification>job done</task-notification>")
	injected.Activity.Governance = allowed
	denied := conversationRecord("observation", "PermissionDenied", "denied", "turn-2", 41*sec)
	denied.Activity.Tool = "Bash"
	settings := conversationRecord("observation", "ConfigChange", "config", "", 50*sec, trace.LabelSettingsFile, "~/.claude/settings.json", trace.LabelConfigSource, "user_settings")
	settings.Activity.Governance = allowed
	return []trace.Record{
		conversationRecord("lifecycle", "SessionStart", "start", "", -61*sec, trace.LabelSessionSource, "startup"),
		conversationRecord("observation", "InstructionsLoaded", "load", "", -60*sec, trace.LabelSettingsFile, "~/.claude/CLAUDE.md", trace.LabelMemoryType, "User", trace.LabelLoadReason, "session_start"),
		prompt,
		withText(conversationRecord("observation", "UserPromptExpansion", "expand", "turn-1", 500*time.Millisecond, trace.LabelCommandName, "review"), trace.ContentCommandArgs, "the auth change"),
		goal,
		withText(conversationRecord("observation", "MessageDisplay", "message", "turn-1", 1500*time.Millisecond), trace.ContentMessage, "Checking the diff\nfirst."),
		bash, otel, edit,
		conversationRecord("observation", "PostToolBatch", "batch", "turn-1", 4*sec),
		reply("stop-1", "I reviewed it.", 10*sec), sent,
		reply("stop-2", markdownReply, 20*sec), review("stop-2", "turn-1", "done", "0", 20*sec),
		conversationRecord("observation", "PreCompact", "compact", "", 30*sec, trace.LabelTrigger, "auto"),
		injected, denied,
		review("stop-3", "turn-2", "skipped", "1", 45*sec, trace.LabelReviewReason, "stop_hook_active"),
		settings,
	}
}

// markdownReply is a reply as Claude writes it: a heading, a list and a table.
// The list document must carry it with its line breaks.
const markdownReply = "## What I kept\r\n\r\n- `auth.go`: the goal needs it\n- `auth_test.go`: covers the change\n\n| File | Kept |\n|---|---|\n| auth.go | yes |"

func seedConversationCLI(t *testing.T) {
	t.Helper()
	dir := seedTimelineCLI(t)
	for i, r := range conversationRecords() {
		writeTimelineCLI(t, dir, r, i > 0)
	}
}

func TestTimelineConversationListGoldenAndDetail(t *testing.T) {
	seedConversationCLI(t)
	schema := timelineSchema(t)
	code, list, output := timelineCLI(t, "")
	if code != exitOK || list["projection_version"] != float64(2) {
		t.Fatalf("list: %v", list)
	}
	for _, gone := range []string{`"usage"`, `"coverage"`, "PostToolBatch", "req_1"} {
		if strings.Contains(output, gone) {
			t.Fatalf("list still carries %s", gone)
		}
	}
	if err := schema.Validate(list); err != nil {
		t.Fatal(err)
	}
	entries := list["groups"].([]any)[0].(map[string]any)["entries"].([]any)
	if text, _ := entries[len(entries)-1].(map[string]any)["text"].(string); text != strings.ReplaceAll(markdownReply, "\r\n", "\n") {
		t.Fatalf("multi-line reply = %q", text)
	}
	snapshot := list["snapshot"].(string) // the golden normalizes it in place
	timelineGolden(t, "conversation", list)
	code, attention, _ := timelineCLI(t, "", "--attention")
	if code != exitOK {
		t.Fatalf("attention: %v", attention)
	}
	if err := schema.Validate(attention); err != nil {
		t.Fatal(err)
	}
	timelineGolden(t, "conversation-attention", attention)
	ids := []string{}
	for _, item := range list["items"].([]any) {
		ids = append(ids, item.(map[string]any)["activity_id"].(string))
	}
	for _, group := range list["groups"].([]any) {
		entries, _ := group.(map[string]any)["entries"].([]any)
		for _, entry := range entries {
			ids = append(ids, entry.(map[string]any)["activity_id"].(string))
		}
	}
	// Lines: two tools, the agent's denial, two markers. Entries: a message, two
	// replies and a stop in the first turn, a could-not-review in the second.
	if len(ids) != 10 {
		t.Fatalf("listed %d activities and entries, want 10: %v", len(ids), ids)
	}
	for _, id := range ids {
		code, detail, _ := timelineCLI(t, "", "--snapshot", snapshot, "--activity-id", id)
		if code != exitOK || detail["projection_version"] != float64(2) {
			t.Fatalf("detail %s: %v", id, detail)
		}
		if err := schema.Validate(detail); err != nil {
			t.Fatalf("detail %s: %v", id, err)
		}
	}
	code, check, _ := timelineCLI(t, "", "--check-snapshot", snapshot)
	if code != exitOK || check["projection_version"] != float64(1) {
		t.Fatalf("snapshot mode left projection 1: %v", check)
	}
}

func TestTimelineAttentionFlagIsListOnly(t *testing.T) {
	seedTimelineCLI(t)
	for _, args := range [][]string{{"--attention=true"}, {"--attention", "--attention"}, {"--raw-fresh", "--attention"}, {"--turns-stdin", "--attention"}, {"--check-snapshot", "x", "--attention"}} {
		if code, doc, _ := timelineCLI(t, "", args...); code != exitUsage || doc["code"] != "invalid_query" {
			t.Fatalf("args %v accepted: %v", args, doc)
		}
	}
	r, err := parseTimelineArgs([]string{"--json", "--session-ref", timelineTestRef, "--attention"})
	if err != nil || !r.filters.Attention || r.mode != "list" {
		t.Fatalf("attention not parsed: %+v %v", r, err)
	}
}

// The list says how many questions, corrections and stopped actions there are,
// and --outcome opens the records behind each number.
func TestTimelineOutcomeOpensTheRecordsOfANumber(t *testing.T) {
	dir := seedTimelineCLI(t)
	call := func(id string, offset time.Duration) trace.Record {
		r := conversationRecord("tool", "PreToolUse", "inv-"+id, "turn", offset)
		r.Correlation.ToolCallID, r.Activity.Tool = id, "Bash"
		return r
	}
	digest, problem := strings.Repeat("a", 32), strings.Repeat("b", 32)
	check := call("held", 0)
	check.Stage, check.Outcome = trace.StagePerCall, "catalyst"
	check.Detail = map[string]any{"verdict": "DENY", "action_digest": digest}
	check.Activity.Hold = &trace.HoldEvidence{Action: digest}
	hold := call("held", time.Second)
	hold.Stage = "activity.governance"
	hold.Activity.Governance = &trace.GovernanceEvidence{Verdict: "deny", Source: "local", Applied: "deny", Emitted: true, Refused: true, WriteState: "complete"}
	hold.Activity.Execution = "prevented"
	hold.Activity.Hold = &trace.HoldEvidence{Action: digest, Guided: true, Corrected: true, Problems: []string{problem}}
	next := call("next", time.Minute)
	next.Stage = "activity.governance"
	next.Activity.Governance = &trace.GovernanceEvidence{Verdict: "allow", Source: "catalyst", WriteState: "not_rendered"}
	nextCheck := call("next", time.Minute-time.Second)
	nextCheck.Stage, nextCheck.Outcome = trace.StagePerCall, "catalyst"
	nextCheck.Detail = map[string]any{"verdict": "ALLOW", "action_digest": strings.Repeat("c", 32)}
	nextCheck.Activity.Hold = &trace.HoldEvidence{Action: strings.Repeat("c", 32), Acts: true}
	for i, r := range []trace.Record{check, hold, nextCheck, next} {
		writeTimelineCLI(t, dir, r, i > 0)
	}
	schema := timelineSchema(t)
	for outcome, want := range map[string]int{"": 2, "asked": 0, "corrected": 1, "stopped": 1} {
		var args []string
		if outcome != "" {
			args = []string{"--outcome", outcome}
		}
		code, doc, _ := timelineCLI(t, "", args...)
		if code != 0 {
			t.Fatalf("%q: exit %d: %v", outcome, code, doc)
		}
		if err := schema.Validate(doc); err != nil {
			t.Fatalf("%q: %v", outcome, err)
		}
		got, _ := json.Marshal(doc["session"].(map[string]any)["decisions"])
		if string(got) != `{"corrected":1,"questions":0,"stopped":1}` {
			t.Errorf("%q: decisions = %s", outcome, got)
		}
		if items := doc["items"].([]any); len(items) != want {
			t.Errorf("%q: %d records, want %d", outcome, len(items), want)
		}
	}
	code, doc, _ := timelineCLI(t, "", "--raw-fresh")
	if code != 0 {
		t.Fatalf("raw: exit %d: %v", code, doc)
	}
	if err := schema.Validate(doc); err != nil {
		t.Errorf("raw: %v", err)
	}
	for _, args := range [][]string{{"--outcome", "other"}, {"--raw-fresh", "--outcome", "asked"}} {
		if code, doc, _ := timelineCLI(t, "", args...); code != exitUsage || doc["code"] != "invalid_query" {
			t.Errorf("args %v accepted: %v", args, doc)
		}
	}
}

func TestTimelineFromEndStartsAListRead(t *testing.T) {
	seedTimelineCLI(t)
	for _, args := range [][]string{{"--from-end=true"}, {"--from-end", "--from-end"}, {"--from-end", "--snapshot", "x", "--cursor", "y"}, {"--from-end", "--snapshot", "x", "--raw"}, {"--from-end", "--raw-fresh"}, {"--from-end", "--turns-stdin"}, {"--from-end", "--check-snapshot", "x"}} {
		if code, doc, _ := timelineCLI(t, "", args...); code != exitUsage || doc["code"] != "invalid_query" {
			t.Fatalf("args %v accepted: %v", args, doc)
		}
	}
	for _, args := range [][]string{{"--from-end"}, {"--from-end", "--attention"}, {"--from-end", "--snapshot", "x", "--query-stdin"}} {
		r, err := parseTimelineArgs(append([]string{"--json", "--session-ref", timelineTestRef}, args...))
		if err != nil || !r.fromEnd || r.mode != "list" {
			t.Fatalf("args %v not parsed: %+v %v", args, r, err)
		}
	}
}

// A relayed model call is kept in the list: it is recorded the way the relay
// records it, through deliverLocalOrRemote, and never evaluated by OpenBox.
func TestTimelineRelayedModelCallIsListed(t *testing.T) {
	isolateHomeOnly(t)
	dir := t.TempDir()
	defer trace.SetDefault(&trace.Writer{Dir: dir})()
	events, err := gatewayemit.EventsFor(gatewayemit.LaneProxy, gatewayemit.Identity{SessionID: "relay-session", ToolName: "claude-code"}, "req-relay", conversationAt,
		gateway.Captured{HTTPMethod: "POST", HTTPURL: "https://api.anthropic.com/v1/messages", HTTPStatus: 200, StartedAt: conversationAt, EndedAt: conversationAt.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	deliver := deliverLocalOrRemote("proxy", trace.StageRelay, func(context.Context, client.DevEvent) bool { return true })
	for _, ev := range events {
		deliver(context.Background(), ev)
	}
	rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Activity != nil })
	if err != nil || len(rows) == 0 {
		t.Fatalf("relay recorded nothing: %v", err)
	}
	b, err := timeline.NewBuilder(timelineTestRef, timeline.Options{BodyLimit: 512, ListOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range rows {
		// The projection is under test here, not the relay's session pinning.
		r.SessionRef = timelineTestRef
		if r.Lane != "proxy" || r.Activity.Kind != "model" || r.Activity.Source != "model" {
			t.Fatalf("relay record shape changed: %+v", r)
		}
		if err = b.Add("e"+string(rune('a'+i)), r); err != nil {
			t.Fatal(err)
		}
	}
	activities, err := b.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	result, err := timeline.Query(context.Background(), timelineTestRef, "snapshot", activities, timeline.Filters{}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Page.Total != 1 || result.Items[0].Kind != "model" || result.Items[0].Source != "model" {
		t.Fatalf("relayed call not listed: %+v", result.Items)
	}
}
