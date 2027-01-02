package timeline

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// hookRecord is one hook invocation's local record as the adapters write it:
// the hook label on every record, the native turn id as both the correlation
// turn and the prompt_id label.
func hookRecord(kind, hook, invocation, turn string, offset time.Duration) trace.Record {
	at := testTime.Add(offset)
	r := trace.ActivityRecord(kind, "hook", at)
	r.TS, r.Stage, r.Lane = at, "activity.local", "hook"
	r.SessionRef, r.Provider, r.SessionID = testScope, "claude-code", "native-session"
	r.HookInvocationID = invocation
	r.Correlation = &trace.Correlation{TurnID: turn, ThreadID: "thread"}
	r.Activity.Execution = "unreported"
	r.Activity.Labels = map[string]string{trace.LabelHook: hook}
	if turn != "" {
		r.Activity.Labels[trace.LabelPromptID] = turn
	}
	return r
}

func label(r trace.Record, pairs ...string) trace.Record {
	for i := 0; i+1 < len(pairs); i += 2 {
		r.Activity.Labels[pairs[i]] = pairs[i+1]
	}
	return r
}

func content(r trace.Record, capture bool, pairs ...string) trace.Record {
	fields := map[string]trace.ContentField{}
	if existing, ok := r.Detail["content"].(map[string]trace.ContentField); ok {
		fields = existing
	}
	if r.Activity.Content == nil {
		r.Activity.Content = map[string]trace.ContentAvailability{}
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		field := trace.CaptureField(pairs[i+1], true, capture)
		fields[pairs[i]], r.Activity.Content[pairs[i]] = field, field.Availability()
	}
	r.Detail = map[string]any{"content": fields}
	return r
}

func typedPromptRecord(invocation, turn, text string, offset time.Duration) trace.Record {
	r := hookRecord("prompt", "UserPromptSubmit", invocation, turn, offset)
	r.Activity.Governance = &trace.GovernanceEvidence{Verdict: "ALLOW", Source: "local", Applied: "allow", WriteState: "empty"}
	return content(r, true, "prompt", text)
}

func actionRecord(call, turn string, offset time.Duration, execution string) trace.Record {
	r := hookRecord("tool", "PostToolUse", "inv-"+call, turn, offset)
	r.Correlation.ToolCallID = call
	r.Activity.Tool, r.Activity.Execution = "Bash", execution
	r.Activity.Governance = &trace.GovernanceEvidence{Verdict: "ALLOW", Source: "local", Applied: "allow", WriteState: "empty"}
	return r
}

// stopTurn is the Stop hook's turn record: Claude's reply as output.
func stopTurn(invocation, turn, reply string, offset time.Duration) trace.Record {
	r := hookRecord("model", "Stop", invocation, turn, offset)
	r.EventType = "TurnCompleted"
	r.Activity.Model = "claude-opus-5-5"
	r = content(r, true, "output", reply)
	r.Activity.Content["input"] = trace.ContentAvailability{State: "provider_unreported"}
	return r
}

func review(invocation, turn, outcome string, flagged int, offset time.Duration) trace.Record {
	r := hookRecord("review", "Stop", invocation, turn, offset)
	r.Activity.Source, r.Stage, r.Lane = "openbox", "activity.review", ""
	r.Activity.Execution = ""
	return label(r, trace.LabelReviewOutcome, outcome, trace.LabelReviewFlagged, strconv.Itoa(flagged))
}

func otelCall(request string, offset time.Duration) trace.Record {
	at := testTime.Add(offset)
	r := trace.ActivityRecord("model", "model", at)
	r.TS, r.Lane, r.Provider, r.SessionRef = at, "otel", "claude-code", testScope
	r.RequestID = request
	r.Correlation = &trace.Correlation{ThreadID: "thread", WireActivityID: "native:otel:" + request}
	r.Activity.Model, r.Activity.Execution = "claude-opus-5-5", "unreported"
	n := 10
	r.Activity.Usage = &trace.UsageEvidence{Scope: "call", Total: &n}
	return r
}

func listActivities(t *testing.T, query string, records ...trace.Record) []Activity {
	t.Helper()
	b, err := NewBuilder(testScope, Options{Query: query, BodyLimit: 512, ListOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range records {
		if err = b.Add(fmt.Sprintf("e%04d", i), r); err != nil {
			t.Fatal(err)
		}
	}
	items, err := b.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func listQuery(t *testing.T, f Filters, cursor string, records ...trace.Record) Result {
	t.Helper()
	result, err := Query(context.Background(), testScope, "snapshot", listActivities(t, f.Query, records...), f, cursor, false)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func groupFor(t *testing.T, r Result, turn string) Group {
	t.Helper()
	for _, g := range r.Groups {
		if g.TurnID == turn {
			return g
		}
	}
	t.Fatalf("no group for turn %q in %+v", turn, r.Groups)
	return Group{}
}

func itemFor(t *testing.T, r Result, match func(Item) bool) Item {
	t.Helper()
	for _, item := range r.Items {
		if match(item) {
			return item
		}
	}
	t.Fatalf("no matching item in %+v", r.Items)
	return Item{}
}

func TestListHidesNoiseAndKeepsActions(t *testing.T) {
	muse := toolRecord("muse", "", "muse-gate", "result_received")
	muse.Activity.Kind, muse.Activity.Source, muse.Activity.Tool, muse.Activity.Model = "model", "model", "", "muse-model"
	muse.RequestID, muse.Correlation.TurnID = "native-request", "turn"
	muse.Activity.Governance = &trace.GovernanceEvidence{Verdict: "ALLOW", Source: "local", Applied: "allow", WriteState: "empty"}
	codexTurn := hookRecord("model", "Stop", "codex-stop", "turn", 50*time.Second)
	codexTurn.Provider, codexTurn.EventType = "codex", "TurnCompleted"
	n := 5
	codexTurn.Activity.Usage = &trace.UsageEvidence{Scope: "turn", Total: &n}
	records := []trace.Record{
		typedPromptRecord("p", "turn", "do the thing", 0),
		actionRecord("call", "turn", time.Second, "succeeded"),
		otelCall("req_1", 2*time.Second),
		muse,
		codexTurn,
		hookRecord("observation", "PostToolBatch", "batch", "turn", 3*time.Second),
		hookRecord("observation", "CwdChanged", "cwd", "turn", 4*time.Second),
		hookRecord("review", "SubagentStop", "sub", "turn", 5*time.Second),
		hookRecord("review", "Stop", "clean-stop", "turn", 6*time.Second),
		review("done-stop", "turn", "done", 0, 7*time.Second),
		label(hookRecord("lifecycle", "SessionStart", "start", "", -time.Minute), trace.LabelSessionSource, "startup"),
		content(hookRecord("observation", "MessageDisplay", "msg", "turn", 8*time.Second), true, trace.ContentMessage, "Looking at the files"),
		label(hookRecord("observation", "InstructionsLoaded", "load-1", "", -50*time.Second), trace.LabelSettingsFile, "~/.claude/CLAUDE.md", trace.LabelMemoryType, "User", trace.LabelLoadReason, "session_start"),
		label(hookRecord("observation", "InstructionsLoaded", "load-2", "turn", 9*time.Second), trace.LabelSettingsFile, "src/CLAUDE.md", trace.LabelMemoryType, "Project", trace.LabelLoadReason, "nested_traversal"),
	}
	all := listActivities(t, "", records...)
	result, err := Query(context.Background(), testScope, "snapshot", all, Filters{}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) <= len(result.Items) {
		t.Fatal("hidden activities left the projection; detail and raw trace need them")
	}
	kinds := map[string]int{}
	for _, item := range result.Items {
		kinds[item.Kind]++
		if item.Kind == "model" && item.Source == "model" && len(item.Governance) == 0 {
			t.Fatalf("ungoverned telemetry model call listed: %+v", item)
		}
		if item.Kind == "prompt" || item.Kind == "goal" || item.Kind == "review" {
			t.Fatalf("group field listed as an item: %+v", item)
		}
	}
	// The tool, the Muse evaluated call, the Codex turn record, the mid-session instruction load.
	if result.Page.Total != 4 || len(result.Items) != 4 {
		t.Fatalf("items = %+v", result.Items)
	}
	museItem := itemFor(t, result, func(i Item) bool { return i.Title == "Model: muse-model" })
	if museItem.Status != "" {
		t.Fatalf("allowed call with output received got a mark: %q", museItem.Status)
	}
	codexItem := itemFor(t, result, func(i Item) bool { return i.Kind == "model" && i.Source == "hook" })
	if codexItem.Status != "" {
		t.Fatalf("Codex turn record got status %q", codexItem.Status)
	}
	tool := itemFor(t, result, func(i Item) bool { return i.Kind == "tool" })
	if tool.Tool != "Bash" || tool.Status != "ok" {
		t.Fatalf("tool item = %+v", tool)
	}
	marker := itemFor(t, result, func(i Item) bool { return i.Marker != nil })
	if *marker.Marker != (Marker{Kind: "instructions", File: "src/CLAUDE.md", Reason: "nested_traversal"}) {
		t.Fatalf("marker = %+v", marker.Marker)
	}
	if !reflect.DeepEqual(result.Session.InstructionFiles, []InstructionFile{{Path: "~/.claude/CLAUDE.md", MemoryType: "User"}}) {
		t.Fatalf("session instruction files = %+v", result.Session.InstructionFiles)
	}
	g := groupFor(t, result, "turn")
	if len(g.Entries) != 1 || g.Entries[0].Kind != "message" || g.Entries[0].Text != "Looking at the files" {
		t.Fatalf("entries = %+v", g.Entries)
	}
	// The raw turns mode still sees every activity of the turn.
	turns, _, err := Turns(context.Background(), all, []string{"turn"})
	if err != nil || len(turns[0].ActivityIDs) < 8 {
		t.Fatalf("turns mode filtered: %+v %v", turns, err)
	}
}

// A hook the conversation has no meaning for never becomes a line, whatever the
// provider adds next; its records stay in Raw trace and detail.
func TestListHooksWithoutMeaningAreHidden(t *testing.T) {
	for _, hook := range []struct{ kind, name string }{
		{"lifecycle", "SessionEnd"},
		{"lifecycle", "SubagentStart"},
		{"observation", "Notification"},
		{"observation", "TeammateIdle"},
		{"observation", "SomeFutureHook"},
	} {
		t.Run(hook.name, func(t *testing.T) {
			result := listQuery(t, Filters{}, "", typedPromptRecord("p", "turn", "x", 0), hookRecord(hook.kind, hook.name, "h", "turn", time.Second))
			if result.Page.Total != 0 {
				t.Fatalf("%s became a line: %+v", hook.name, result.Items)
			}
		})
	}
	denied := listQuery(t, Filters{}, "", typedPromptRecord("p", "turn", "x", 0), hookRecord("observation", "PermissionDenied", "d", "turn", time.Second))
	if len(denied.Items) != 1 || denied.Items[0].Status != "denied" {
		t.Fatalf("a standalone denial must stay a line: %+v", denied.Items)
	}
	bash := hookRecord("observation", "PermissionDenied", "d", "turn", time.Second)
	bash.Activity.Tool = "Bash"
	named := listQuery(t, Filters{}, "", typedPromptRecord("p", "turn", "x", 0), bash)
	if len(named.Items) != 1 || named.Items[0].Title != "Bash" || named.Items[0].Tool != "Bash" {
		t.Fatalf("a denial naming its tool is titled by that tool, never as a generic observation: %+v", named.Items)
	}
}

// legacyHook is a hook invocation recorded before activities carried labels:
// only its hook.in record names the hook, through its event type.
func legacyHook(kind, hook, invocation, turn string, offset time.Duration) []trace.Record {
	in := hookRecord(kind, hook, invocation, turn, offset)
	in.Stage, in.EventType, in.Activity.Labels = "hook.in", hook, nil
	local := hookRecord(kind, hook, invocation, turn, offset)
	local.Activity.Labels = nil
	return []trace.Record{in, local}
}

// Sessions recorded before this change still read as a conversation: the hook
// name comes from the invocation's own hook.in record.
func TestListLegacyRecordsUseTheHookInEventType(t *testing.T) {
	records := []trace.Record{typedPromptRecord("p", "turn", "x", 0), actionRecord("call", "turn", time.Second, "succeeded")}
	for i, hook := range []struct{ kind, name string }{
		{"observation", "PostToolBatch"}, {"observation", "InstructionsLoaded"}, {"observation", "MessageDisplay"},
		{"observation", "CwdChanged"}, {"observation", "UserPromptExpansion"}, {"lifecycle", "SessionStart"},
		{"lifecycle", "SessionEnd"}, {"review", "SubagentStop"}, {"review", "Stop"},
	} {
		records = append(records, legacyHook(hook.kind, hook.name, hook.name, "turn", time.Duration(i+2)*time.Second)...)
	}
	if result := listQuery(t, Filters{}, "", records...); result.Page.Total != 1 || result.Items[0].Kind != "tool" {
		t.Fatalf("legacy noise listed: %+v", result.Items)
	}
	denied := legacyHook("observation", "PermissionDenied", "deny", "turn", time.Second)
	if result := listQuery(t, Filters{}, "", denied...); len(result.Items) != 1 || result.Items[0].Status != "denied" {
		t.Fatalf("legacy denial lost: %+v", result.Items)
	}
	stop := legacyHook("review", "Stop", "stop", "turn", 5*time.Second)
	sent := hookRecord("review", "Stop", "stop", "turn", 5*time.Second)
	sent.Stage, sent.Activity.Source, sent.Activity.Labels = "activity.review", "openbox", nil
	sent.Activity.Governance = &trace.GovernanceEvidence{Verdict: "review", Source: "local_constraints", Applied: "block", Emitted: true, Refused: true, WriteState: "complete"}
	result := listQuery(t, Filters{}, "", append(stop, typedPromptRecord("p", "turn", "x", 0), sent)...)
	if len(result.Items) != 0 {
		t.Fatalf("a legacy OpenBox stop became a line: %+v", result.Items)
	}
	if g := groupFor(t, result, "turn"); len(g.Entries) != 1 || g.Entries[0].Kind != "stop" || g.Entries[0].Reached == nil || !*g.Entries[0].Reached {
		t.Fatalf("a legacy OpenBox stop must be a stop entry: %+v", g.Entries)
	}
}

// A permission request repeats the tool line it asks about, and an observation
// that names no hook at all never meant anything a developer reads.
func TestListPermissionRequestsAndNamelessObservationsAreHidden(t *testing.T) {
	request := hookRecord("tool", "PermissionRequest", "req", "turn", time.Second)
	request.Activity.Tool = "AskUserQuestion"
	nameless := hookRecord("observation", "", "obs", "turn", 2*time.Second)
	nameless.Activity.Labels = nil
	if result := listQuery(t, Filters{}, "", typedPromptRecord("p", "turn", "x", 0), request, nameless); result.Page.Total != 0 {
		t.Fatalf("listed: %+v", result.Items)
	}
	governed := hookRecord("observation", "", "gov", "turn", 3*time.Second)
	governed.Activity.Labels = nil
	governed.Activity.Governance = &trace.GovernanceEvidence{Verdict: "BLOCK", Source: "local", Applied: "deny", Emitted: true, Refused: true, WriteState: "complete"}
	if result := listQuery(t, Filters{}, "", typedPromptRecord("p", "turn", "x", 0), governed); len(result.Items) != 1 || result.Items[0].Status != "blocked" {
		t.Fatalf("an observation OpenBox decided about must stay: %+v", result.Items)
	}
}

// A marker's title names the moment, so search finds it by what it says.
func TestListMarkerTitlesNameTheMoment(t *testing.T) {
	for _, tc := range []struct {
		marker trace.Record
		want   string
	}{
		{label(hookRecord("lifecycle", "SessionStart", "s", "", 0), trace.LabelSessionSource, "resume"), "Session resumed"},
		{label(hookRecord("lifecycle", "SessionStart", "c", "", 0), trace.LabelSessionSource, "clear"), "Context cleared"},
		{label(hookRecord("lifecycle", "PreCompact", "k", "", 0), trace.LabelTrigger, "auto"), "Context compacted"},
		{label(hookRecord("observation", "ConfigChange", "g", "", 0), trace.LabelSettingsFile, "x.json"), "Settings change"},
		{label(hookRecord("observation", "InstructionsLoaded", "i", "", 0), trace.LabelLoadReason, "nested_traversal"), "Instructions loaded"},
	} {
		result := listQuery(t, Filters{}, "", tc.marker)
		if len(result.Items) != 1 || result.Items[0].Title != tc.want {
			t.Fatalf("marker title = %+v, want %q", result.Items, tc.want)
		}
	}
}

// Every turn group says who started it; one whose records carry no turn id was
// started by nothing the developer typed, and says so with "none".
func TestListTurnGroupWithoutTurnIDStillHasAPrompt(t *testing.T) {
	result := listQuery(t, Filters{}, "", actionRecord("call", "", time.Second, "succeeded"))
	if len(result.Groups) != 1 || result.Groups[0].Kind != "turn" || result.Groups[0].Prompt == nil || result.Groups[0].Prompt.State != "none" {
		t.Fatalf("groups = %+v", result.Groups)
	}
}

// Consecutive actions with no turn id in one thread are one group, broken by
// anything else the list shows between them; paging keeps every line once.
func TestListTurnlessActionsShareAGroup(t *testing.T) {
	var records []trace.Record
	for i := range 3 {
		records = append(records, actionRecord("early-"+strconv.Itoa(i), "", time.Duration(i)*time.Second, "succeeded"))
	}
	records = append(records, typedPromptRecord("p", "T", "a typed turn", time.Minute), actionRecord("in-turn", "T", time.Minute+time.Second, "succeeded"))
	for i := range 30 {
		records = append(records, actionRecord("late-"+strconv.Itoa(i), "", 2*time.Minute+time.Duration(i)*time.Second, "succeeded"))
	}
	other := actionRecord("other-thread", "", 2*time.Minute+500*time.Millisecond, "succeeded")
	other.Correlation.ThreadID = "another-thread"
	records = append(records, other)
	seen := map[string]bool{}
	var shape []string
	cursor := ""
	for {
		page := listQuery(t, Filters{}, cursor, records...)
		for _, g := range page.Groups {
			if g.TurnID == "" && (g.Prompt == nil || g.Prompt.State != "none") {
				t.Fatalf("turnless group prompt = %+v", g.Prompt)
			}
			label := g.TurnID
			if label == "" {
				label = "turnless:" + g.ThreadID
			}
			if !g.ContinuedBefore {
				shape = append(shape, label)
			}
		}
		for _, item := range page.Items {
			if seen[item.ID] {
				t.Fatalf("line %s on two pages", item.ID)
			}
			seen[item.ID] = true
		}
		if cursor = page.Page.NextCursor; cursor == "" {
			break
		}
	}
	if len(seen) != 35 {
		t.Fatalf("lines = %d, want 35", len(seen))
	}
	// The other thread's action interrupts the late run once.
	want := []string{"turnless:thread", "T", "turnless:thread", "turnless:another-thread", "turnless:thread"}
	if !slices.Equal(shape, want) {
		t.Fatalf("groups = %v, want %v", shape, want)
	}
}

func TestListPromptStates(t *testing.T) {
	withState := func(turn, state string) trace.Record {
		r := hookRecord("prompt", "UserPromptSubmit", "p-"+turn, turn, 0)
		r.Activity.Content = map[string]trace.ContentAvailability{"prompt": {State: state}}
		r.Detail = map[string]any{"content": map[string]trace.ContentField{"prompt": {State: state}}}
		return r
	}
	unreadable := withState("unreadable", "captured") // captured, but no readable value
	for name, tc := range map[string]struct {
		records []trace.Record
		turn    string
		want    string
	}{
		"not recorded (private)": {[]trace.Record{withState("private", "not_recorded")}, "private", "withheld"},
		"unreadable":             {[]trace.Record{unreadable}, "unreadable", "withheld"},
		"provider unreported":    {[]trace.Record{withState("unreported", "provider_unreported")}, "unreported", "withheld"},
		"capture off":            {[]trace.Record{content(hookRecord("prompt", "UserPromptSubmit", "p", "off", 0), false, "prompt", "words")}, "off", "capture_disabled"},
		"only injected":          {[]trace.Record{typedPromptRecord("p", "inj", "<task-notification>x</task-notification>", 0)}, "inj", "injected"},
		"no prompt at all":       {[]trace.Record{actionRecord("c", "bare", 0, "succeeded")}, "bare", "injected"},
	} {
		t.Run(name, func(t *testing.T) {
			if p := groupFor(t, listQuery(t, Filters{}, "", tc.records...), tc.turn).Prompt; p.State != tc.want || p.Text != "" {
				t.Fatalf("prompt = %+v, want state %s", p, tc.want)
			}
		})
	}
	// Captured command arguments show with any prompt state.
	expansion := content(label(hookRecord("observation", "UserPromptExpansion", "x", "private", time.Second), trace.LabelCommandName, "deploy"), true, trace.ContentCommandArgs, "staging")
	if p := groupFor(t, listQuery(t, Filters{}, "", withState("private", "not_recorded"), expansion), "private").Prompt; p.State != "withheld" || p.Command != "deploy" || p.Args != "staging" {
		t.Fatalf("withheld prompt with captured args = %+v", p)
	}
}

// Claude's prose keeps its line breaks so its Markdown renders; every other
// control and bidi character is still removed. Other text stays one line.
func TestListProseKeepsLineBreaks(t *testing.T) {
	reply := "## Plan\r\n\r\n- one\n  - nested\n- two   spaced\x07\n\n\n\n| a | b |\n|---|---|\n| 1 | 2 |   \n\nend‮ here "
	sent := content(review("stop", "turn", "sent", 1, 11*time.Second), true, trace.ContentQuestion, "why\nthis?")
	result := listQuery(t, Filters{}, "",
		typedPromptRecord("p", "turn", "x", 0),
		content(hookRecord("observation", "MessageDisplay", "m", "turn", time.Second), true, trace.ContentMessage, "Step 1\nStep\t2"),
		stopTurn("stop", "turn", reply, 10*time.Second),
		sent,
	)
	g := groupFor(t, result, "turn")
	if len(g.Entries) != 3 {
		t.Fatalf("entries = %+v", g.Entries)
	}
	if g.Entries[0].Text != "Step 1\nStep\t2" {
		t.Fatalf("message = %q", g.Entries[0].Text)
	}
	want := "## Plan\n\n- one\n  - nested\n- two spaced\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\nend here"
	if g.Entries[1].Text != want {
		t.Fatalf("reply = %q\nwant  %q", g.Entries[1].Text, want)
	}
	if g.Entries[2].Question != "why this?" {
		t.Fatalf("question = %q", g.Entries[2].Question)
	}
}

// A settings change carries the same status an action would; one that needs
// attention is returned by the attention filter.
func TestListSettingsMarkerStatus(t *testing.T) {
	change := func(invocation string, g trace.GovernanceEvidence) trace.Record {
		r := label(hookRecord("observation", "ConfigChange", invocation, "", time.Second), trace.LabelSettingsFile, "~/.claude/settings.json")
		r.Activity.Governance = &g
		return r
	}
	for name, tc := range map[string]struct {
		governance trace.GovernanceEvidence
		want       string
		attention  bool
	}{
		"block never landed": {trace.GovernanceEvidence{Verdict: "BLOCK", Applied: "deny", Refused: true, WriteState: "failed"}, "block_not_applied", true},
		"blocked":            {trace.GovernanceEvidence{Verdict: "BLOCK", Applied: "deny", Emitted: true, Refused: true, WriteState: "complete"}, "blocked", true},
		"held":               {trace.GovernanceEvidence{Verdict: "REQUIRE_APPROVAL", Applied: "ask", Emitted: true, WriteState: "complete"}, "held", true},
		"unknown verdict":    {trace.GovernanceEvidence{Verdict: "SOMETHING_NEW"}, "unknown", true},
		"allowed":            {trace.GovernanceEvidence{Verdict: "ALLOW", Applied: "allow", WriteState: "empty"}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := change("config-"+name, tc.governance)
			result := listQuery(t, Filters{}, "", r)
			if len(result.Items) != 1 || result.Items[0].Marker == nil || result.Items[0].Status != tc.want {
				t.Fatalf("marker = %+v", result.Items)
			}
			if attention := listQuery(t, Filters{Attention: true}, "", r); (len(attention.Items) == 1) != tc.attention {
				t.Fatalf("attention items = %+v", attention.Items)
			}
		})
	}
}

func TestListTwoStopReviewedTurn(t *testing.T) {
	sent := review("stop-1", "turn", "sent", 2, 10*time.Second)
	sent = content(sent, true, trace.ContentQuestion, "Why did you change auth.go?")
	sent.Activity.Governance = &trace.GovernanceEvidence{Verdict: "review", Source: "local_constraints", Applied: "block", Emitted: true, Refused: true, WriteState: "complete"}
	records := []trace.Record{
		typedPromptRecord("p", "turn", "fix the login bug", 0),
		actionRecord("call", "turn", time.Second, "succeeded"),
		stopTurn("stop-1", "turn", "I fixed it.", 9*time.Second),
		sent,
		stopTurn("stop-2", "turn", "I kept the auth.go change because the goal needs it.", 20*time.Second),
		review("stop-2", "turn", "done", 0, 21*time.Second),
	}
	all := listActivities(t, "", records...)
	for _, a := range all {
		if len(a.Item.Conflicts) > 0 {
			t.Fatalf("two Stops in one turn conflict: %+v", a.Item)
		}
	}
	result := listQuery(t, Filters{}, "", records...)
	g := groupFor(t, result, "turn")
	var kinds []string
	for _, e := range g.Entries {
		kinds = append(kinds, e.Kind)
	}
	if !slices.Equal(kinds, []string{"reply", "stop", "reply"}) {
		t.Fatalf("entries = %+v", g.Entries)
	}
	if g.Entries[0].Text != "I fixed it." || g.Entries[2].Text != "I kept the auth.go change because the goal needs it." {
		t.Fatalf("reply text = %+v", g.Entries)
	}
	stop := g.Entries[1]
	if stop.Question != "Why did you change auth.go?" || stop.Reached == nil || !*stop.Reached {
		t.Fatalf("stop entry = %+v", stop)
	}
	if g.Model != "claude-opus-5-5" || g.Summary == nil || *g.Summary != (Summary{Actions: 1, Stops: 1}) {
		t.Fatalf("group = %+v", g)
	}
	if g.Prompt == nil || g.Prompt.State != "captured" || g.Prompt.Text != "fix the login bug" {
		t.Fatalf("prompt = %+v", g.Prompt)
	}
	attention := listQuery(t, Filters{Attention: true}, "", records...)
	if len(attention.Items) != 0 || len(attention.Groups) != 1 || attention.Groups[0].TurnID != "turn" || len(attention.Groups[0].Entries) != 3 {
		t.Fatalf("a stopped turn must stay under attention: %+v", attention)
	}
}

func TestListStopNotReachedWhenRefusalTorn(t *testing.T) {
	sent := review("stop-1", "turn", "sent", 1, 10*time.Second)
	sent.Activity.Governance = &trace.GovernanceEvidence{Verdict: "review", Source: "local_constraints", Applied: "block", Emitted: false, Refused: true, WriteState: "failed"}
	result := listQuery(t, Filters{}, "", typedPromptRecord("p", "turn", "x", 0), sent)
	g := groupFor(t, result, "turn")
	if len(g.Entries) != 1 || g.Entries[0].Reached == nil || *g.Entries[0].Reached {
		t.Fatalf("unsent stop claimed to reach the agent: %+v", g.Entries)
	}
}

func TestListSkippedReviewPerReason(t *testing.T) {
	for _, reason := range []string{"pending_question", "pending_ask", "stop_hook_active", "state_error"} {
		t.Run(reason, func(t *testing.T) {
			skipped := label(review("stop", "turn", "skipped", 3, 5*time.Second), trace.LabelReviewReason, reason)
			records := []trace.Record{typedPromptRecord("p", "turn", "x", 0), skipped}
			for _, f := range []Filters{{}, {Attention: true}} {
				result := listQuery(t, f, "", records...)
				g := groupFor(t, result, "turn")
				if len(g.Entries) != 1 || g.Entries[0].Kind != "could_not_review" || g.Entries[0].Reason != reason || g.Entries[0].Flagged == nil || *g.Entries[0].Flagged != 3 {
					t.Fatalf("entries = %+v", g.Entries)
				}
			}
		})
	}
}

func largeTurn(failed ...int) []trace.Record {
	records := []trace.Record{typedPromptRecord("p", "big", "refactor everything", 0)}
	goal := hookRecord("goal", "", "", "big", time.Second)
	goal.Activity.Source, goal.Stage, goal.Lane, goal.HookInvocationID = "inference", "activity.goal", "", ""
	goal.Correlation.ThreadID = ""
	records = append(records, content(goal, true, "goal", "Refactor the module", "prompt", "refactor everything"))
	for i := range 60 {
		execution := "succeeded"
		if slices.Contains(failed, i) {
			execution = "failed"
		}
		records = append(records, actionRecord("c"+strconv.Itoa(i), "big", time.Duration(i+2)*time.Second, execution))
	}
	records = append(records, stopTurn("stop", "big", "Done refactoring.", 2*time.Minute))
	return records
}

func TestListTurnFieldsIdenticalOnEveryPage(t *testing.T) {
	records := largeTurn(5, 50)
	var pages []Result
	cursor := ""
	for {
		page := listQuery(t, Filters{}, cursor, records...)
		pages = append(pages, page)
		if cursor = page.Page.NextCursor; cursor == "" {
			break
		}
	}
	if len(pages) != 3 || pages[0].Page.Total != 60 {
		t.Fatalf("pages = %d, total %d", len(pages), pages[0].Page.Total)
	}
	first := groupFor(t, pages[0], "big")
	if first.Goal != "Refactor the module" || first.Summary.Actions != 60 || first.Summary.Failed != 2 || len(first.Entries) != 1 {
		t.Fatalf("turn fields = %+v", first)
	}
	for _, page := range pages[1:] {
		g := groupFor(t, page, "big")
		if !reflect.DeepEqual(g.Prompt, first.Prompt) || g.Goal != first.Goal || g.Model != first.Model || !reflect.DeepEqual(g.Entries, first.Entries) || !reflect.DeepEqual(g.Summary, first.Summary) {
			t.Fatalf("turn fields differ between pages:\n%+v\n%+v", first, g)
		}
	}
}

func TestListAttentionAcrossPages(t *testing.T) {
	records := largeTurn(5, 50)
	result := listQuery(t, Filters{Attention: true}, "", records...)
	if result.Page.Total != 2 || len(result.Items) != 2 || result.Page.NextCursor != "" {
		t.Fatalf("attention page = %+v", result.Page)
	}
	for _, item := range result.Items {
		if item.Status != "failed" {
			t.Fatalf("non-attention item: %+v", item)
		}
	}
	if g := groupFor(t, result, "big"); g.Summary.Actions != 60 {
		t.Fatal("attention filter changed the turn summary")
	}
	plain := listQuery(t, Filters{}, "", records...)
	if _, err := Query(context.Background(), testScope, "snapshot", listActivities(t, "", records...), Filters{Attention: true}, plain.Page.NextCursor, false); err == nil {
		t.Fatal("cursor accepted across the attention filter")
	}
}

func TestListGroupsOldestFirstWithMarkers(t *testing.T) {
	compact := label(hookRecord("observation", "PreCompact", "compact", "", 30*time.Minute), trace.LabelTrigger, "auto")
	resume := content(label(hookRecord("lifecycle", "SessionStart", "resume", "", 2*time.Hour), trace.LabelSessionSource, "resume"), true, trace.ContentSessionTitle, "Onboard‮ steps")
	settings := label(hookRecord("observation", "ConfigChange", "config", "", 90*time.Minute), trace.LabelSettingsFile, "~/.claude/settings.json", trace.LabelConfigSource, "user_settings")
	settings.Activity.Governance = &trace.GovernanceEvidence{Verdict: "ALLOW", Source: "local", Applied: "allow", WriteState: "empty"}
	records := []trace.Record{
		actionRecord("b1", "B", time.Hour, "succeeded"),
		typedPromptRecord("pa", "A", "first", 0),
		actionRecord("a1", "A", time.Second, "succeeded"),
		compact, resume, settings,
		hookRecord("lifecycle", "SessionStart", "clear", "", 3*time.Hour),
		typedPromptRecord("pb", "B", "second", time.Hour-time.Second),
	}
	records[6] = label(records[6], trace.LabelSessionSource, "clear")
	result := listQuery(t, Filters{}, "", records...)
	var order []string
	for _, g := range result.Groups {
		if g.Kind == "marker" {
			item := itemFor(t, result, func(i Item) bool { return i.ID == g.ActivityIDs[0] })
			order = append(order, "marker:"+item.Marker.Kind)
			continue
		}
		order = append(order, "turn:"+g.TurnID)
	}
	want := []string{"turn:A", "marker:compact", "turn:B", "marker:settings", "marker:resume", "marker:clear"}
	if !slices.Equal(order, want) {
		t.Fatalf("group order = %v, want %v", order, want)
	}
	m := itemFor(t, result, func(i Item) bool { return i.Marker != nil && i.Marker.Kind == "resume" }).Marker
	if m.Title != "Onboard steps" {
		t.Fatalf("resume title = %q", m.Title)
	}
	if s := itemFor(t, result, func(i Item) bool { return i.Marker != nil && i.Marker.Kind == "settings" }).Marker; s.File != "~/.claude/settings.json" || s.Decision != "allow" {
		t.Fatalf("settings marker = %+v", s)
	}
	if c := itemFor(t, result, func(i Item) bool { return i.Marker != nil && i.Marker.Kind == "compact" }).Marker; c.Trigger != "auto" {
		t.Fatalf("compact marker = %+v", c)
	}
}

func TestListGoalJoinsByPromptIDThenText(t *testing.T) {
	byID := hookRecord("goal", "", "", "B", 70*time.Minute)
	byID.Activity.Source, byID.Stage, byID.Lane, byID.HookInvocationID = "inference", "activity.goal", "", ""
	byID.Correlation = &trace.Correlation{TurnID: "B"}
	byID = content(byID, true, "goal", "Goal from id", "prompt", "unrelated text")
	old := trace.ActivityRecord("goal", "inference", testTime.Add(2*time.Minute))
	old.TS, old.Stage, old.Provider, old.SessionRef = old.OccurredAt, "activity.goal", "claude-code", testScope
	old = content(old, true, "goal", "Goal from text", "prompt", "first prompt")
	result := listQuery(t, Filters{}, "", typedPromptRecord("pa", "A", "first prompt", 0), typedPromptRecord("pb", "B", "second prompt", time.Hour), byID, old)
	if g := groupFor(t, result, "A"); g.Goal != "Goal from text" {
		t.Fatalf("text-matched goal = %q", g.Goal)
	}
	if g := groupFor(t, result, "B"); g.Goal != "Goal from id" {
		t.Fatalf("id-joined goal = %q", g.Goal)
	}
	if len(result.Groups) != 2 || result.Page.Total != 0 {
		t.Fatalf("goals made their own groups or items: %+v", result)
	}
}

func TestListInjectedPromptIsNeverThePrompt(t *testing.T) {
	result := listQuery(t, Filters{}, "",
		typedPromptRecord("p1", "A", "<task-notification>background job done</task-notification>", 0),
		typedPromptRecord("p2", "A", "  continue please", time.Second),
		typedPromptRecord("p3", "B", "<task-notification>only injected</task-notification>", time.Hour),
		actionRecord("c", "C", 2*time.Hour, "succeeded"),
	)
	if p := groupFor(t, result, "A").Prompt; p.State != "captured" || p.Text != "continue please" {
		t.Fatalf("typed prompt = %+v", p)
	}
	// Only an opening tag marks an injected prompt; typed text may start with "<".
	for _, typed := range []string{"<= is wrong here", "<scrubbed: developer prompt>", "<3 thanks"} {
		r := listQuery(t, Filters{}, "", typedPromptRecord("p", "D", typed, 0))
		if p := groupFor(t, r, "D").Prompt; p.State != "captured" || p.Text != typed {
			t.Fatalf("typed %q read as %+v", typed, p)
		}
	}
	for _, turn := range []string{"B", "C"} {
		if p := groupFor(t, result, turn).Prompt; p.State != "injected" || p.Text != "" {
			t.Fatalf("turn %s prompt = %+v", turn, p)
		}
	}
}

func TestListEntryTextIsCleanedAndCapped(t *testing.T) {
	long := strings.Repeat("a", 3000)
	result := listQuery(t, Filters{}, "",
		typedPromptRecord("p", "turn", "line one\nline‮two\x07", 0),
		content(hookRecord("observation", "MessageDisplay", "m1", "turn", time.Second), true, trace.ContentMessage, "hello⁦ world\r\n"+long),
		stopTurn("stop", "turn", long+"tail", 10*time.Second),
	)
	g := groupFor(t, result, "turn")
	if g.Prompt.Text != "line one line two" {
		t.Fatalf("prompt text = %q", g.Prompt.Text)
	}
	if len(g.Entries) != 2 {
		t.Fatalf("entries = %+v", g.Entries)
	}
	if !strings.HasPrefix(g.Entries[0].Text, "hello world\na") || len(g.Entries[0].Text) > 1024 {
		t.Fatalf("message = %q (%d bytes)", g.Entries[0].Text[:20], len(g.Entries[0].Text))
	}
	if len(g.Entries[1].Text) > 2048 || strings.Contains(g.Entries[1].Text, "tail") {
		t.Fatalf("reply not capped: %d bytes", len(g.Entries[1].Text))
	}
}

func TestListMessageStartingAReplyIsNotRepeated(t *testing.T) {
	result := listQuery(t, Filters{}, "",
		typedPromptRecord("p", "turn", "x", 0),
		content(hookRecord("observation", "MessageDisplay", "m1", "turn", time.Second), true, trace.ContentMessage, "Working on it."),
		content(hookRecord("observation", "MessageDisplay", "m2", "turn", 9*time.Second), true, trace.ContentMessage, "All done. The"),
		stopTurn("stop", "turn", "All done. The tests pass.", 10*time.Second),
	)
	g := groupFor(t, result, "turn")
	if len(g.Entries) != 2 || g.Entries[0].Text != "Working on it." || g.Entries[1].Kind != "reply" {
		t.Fatalf("entries = %+v", g.Entries)
	}
}

func TestListCaptureOffTextIsAbsent(t *testing.T) {
	prompt := hookRecord("prompt", "UserPromptSubmit", "p", "turn", 0)
	prompt = content(prompt, false, "prompt", "secret prompt words")
	msg := content(hookRecord("observation", "MessageDisplay", "m", "turn", time.Second), false, trace.ContentMessage, "secret message words")
	reply := hookRecord("model", "Stop", "stop", "turn", 5*time.Second)
	reply.EventType = "TurnCompleted"
	reply = content(reply, false, "output", "secret reply words")
	sent := content(review("stop", "turn", "sent", 1, 6*time.Second), false, trace.ContentQuestion, "secret question words")
	expansion := label(hookRecord("observation", "UserPromptExpansion", "x", "turn", -time.Second), trace.LabelCommandName, "deploy")
	expansion = content(expansion, false, trace.ContentCommandArgs, "secret args words")
	result := listQuery(t, Filters{}, "", prompt, msg, reply, sent, expansion)
	raw, _ := json.Marshal(result)
	if strings.Contains(string(raw), "secret") {
		t.Fatalf("capture-off text escaped: %s", raw)
	}
	g := groupFor(t, result, "turn")
	if g.Prompt.State != "capture_disabled" || g.Prompt.Command != "deploy" || g.Prompt.Args != "" {
		t.Fatalf("prompt = %+v", g.Prompt)
	}
	// The reply and the stop still happened; a message with no captured text
	// says nothing, so it is not an entry.
	if len(g.Entries) != 2 || g.Entries[0].Kind != "reply" || g.Entries[1].Kind != "stop" {
		t.Fatalf("entries = %+v", g.Entries)
	}
	if searched := listQuery(t, Filters{Query: "secret"}, "", prompt, msg, reply, sent, expansion); len(searched.Groups) != 0 {
		t.Fatal("search matched text that was never captured")
	}
}

func TestListSlashCommandArguments(t *testing.T) {
	expansion := func(args ...string) trace.Record {
		r := label(hookRecord("observation", "UserPromptExpansion", "x", "turn", time.Second), trace.LabelCommandName, "ak-help")
		if len(args) > 0 {
			r = content(r, true, trace.ContentCommandArgs, args[0])
		}
		return r
	}
	for name, tc := range map[string]struct {
		records []trace.Record
		args    string
	}{
		"captured args":         {[]trace.Record{typedPromptRecord("p", "turn", "/ak-help ignored", 0), expansion("how do I\nplan")}, "how do I plan"},
		"args from prompt text": {[]trace.Record{typedPromptRecord("p", "turn", "/ak-help   explain the‮ hooks ", 0), expansion()}, "explain the hooks"},
		"no args":               {[]trace.Record{typedPromptRecord("p", "turn", "please run help", 0), expansion()}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			result := listQuery(t, Filters{}, "", tc.records...)
			p := groupFor(t, result, "turn").Prompt
			if p.Command != "ak-help" || p.Args != tc.args {
				t.Fatalf("prompt = %+v", p)
			}
			if result.Page.Total != 0 {
				t.Fatal("the expansion was listed as an item")
			}
		})
	}
}

func TestListLabelsSurviveBuildAndAreAllowlisted(t *testing.T) {
	r := label(hookRecord("observation", "ConfigChange", "config", "", 0), trace.LabelSettingsFile, "~/.claude/settings.json", "unlisted", "drop me")
	r.Activity.Labels[trace.LabelConfigSource] = "user\x00settings"
	all := listActivities(t, "", r)
	if len(all) != 1 {
		t.Fatalf("activities = %d", len(all))
	}
	labels := all[0].labels
	if labels[trace.LabelSettingsFile] != "~/.claude/settings.json" || labels[trace.LabelHook] != "ConfigChange" {
		t.Fatalf("labels lost: %v", labels)
	}
	if _, ok := labels["unlisted"]; ok {
		t.Fatal("an unlisted label survived")
	}
	if strings.ContainsRune(labels[trace.LabelConfigSource], 0) {
		t.Fatal("a control character survived in a label")
	}
}

func TestListFactsRecordJoinsItsInvocation(t *testing.T) {
	local := label(hookRecord("lifecycle", "SessionStart", "start", "", 0), trace.LabelSessionSource, "resume")
	facts := hookRecord("lifecycle", "SessionStart", "start", "", time.Millisecond)
	facts.Stage = "activity.facts"
	facts = content(facts, true, trace.ContentSessionTitle, "Fix onboarding")
	all := listActivities(t, "", local, facts)
	if len(all) != 1 || all[0].Item.EvidenceCount != 2 {
		t.Fatalf("facts record did not join its invocation: %d activities", len(all))
	}
	result, err := Query(context.Background(), testScope, "snapshot", all, Filters{}, "", false)
	if err != nil || len(result.Items) != 1 || result.Items[0].Marker == nil || result.Items[0].Marker.Title != "Fix onboarding" {
		t.Fatalf("resume marker = %+v %v", result.Items, err)
	}
}

func TestListStopTurnRecordsAreOnePerInvocation(t *testing.T) {
	first := stopTurn("stop-1", "turn", "one", time.Second)
	started := first
	started.EventType = "TurnStarted"
	started.Activity = &trace.ActivityEvidence{Version: 1, Kind: "model", Source: "hook", Labels: map[string]string{trace.LabelHook: "Stop"}}
	all := listActivities(t, "", first, started, stopTurn("stop-2", "turn", "two", 2*time.Second))
	if len(all) != 2 {
		t.Fatalf("Stop turn records = %d activities, want one per Stop", len(all))
	}
	ids := map[string]bool{}
	for _, a := range all {
		ids[a.Item.ID] = true
	}
	evidence := []Evidence{}
	for i, r := range []trace.Record{first, started, stopTurn("stop-2", "turn", "two", 2*time.Second)} {
		identity := trace.Record{Provider: r.Provider, SessionRef: r.SessionRef, HookInvocationID: r.HookInvocationID, Correlation: r.Correlation, Activity: &trace.ActivityEvidence{Version: 1, Kind: r.Activity.Kind, Source: r.Activity.Source}}
		evidence = append(evidence, Evidence{ID: fmt.Sprintf("e%04d", i), Record: identity})
	}
	membership, err := Membership(context.Background(), testScope, evidence)
	if err != nil || len(membership) != 2 {
		t.Fatalf("membership = %v %v", membership, err)
	}
	for id := range membership {
		if !ids[id] {
			t.Fatalf("detail membership %s does not match the list identity", id)
		}
	}
}

// A finished review adds nothing a developer reads: the stop it answered and
// the reply that answered it are already in the conversation.
func TestListDoneReviewIsNeverALine(t *testing.T) {
	absent := review("stop-a", "turn", "done", 0, time.Second)
	delete(absent.Activity.Labels, trace.LabelReviewFlagged)
	for name, tc := range map[string]struct {
		record trace.Record
		lines  int
	}{
		"flagged zero":   {review("stop-z", "turn", "done", 0, time.Second), 0},
		"flagged absent": {absent, 0},
		"flagged two":    {review("stop-f", "turn", "done", 2, time.Second), 0},
	} {
		t.Run(name, func(t *testing.T) {
			if result := listQuery(t, Filters{}, "", typedPromptRecord("p", "turn", "x", 0), tc.record); result.Page.Total != tc.lines {
				t.Fatalf("lines = %d, want %d", result.Page.Total, tc.lines)
			}
		})
	}
}

func TestListDenialMergedIntoItsToolIsStillADenial(t *testing.T) {
	pre := hookRecord("tool", "PreToolUse", "pre", "turn", 0)
	pre.Correlation.ToolCallID, pre.Activity.Tool, pre.Activity.Execution = "call", "Bash", "not_observed"
	denied := hookRecord("tool", "PermissionDenied", "denied", "turn", time.Second)
	denied.Correlation.ToolCallID, denied.Activity.Tool = "call", "Bash"
	result := listQuery(t, Filters{}, "", pre, denied)
	if len(result.Items) != 1 || result.Items[0].Status != "denied" {
		t.Fatalf("merged denial = %+v", result.Items)
	}
}

func TestListBlockedPromptStaysALine(t *testing.T) {
	blocked := typedPromptRecord("p", "turn", "delete prod", 0)
	blocked.Activity.Governance = &trace.GovernanceEvidence{Verdict: "BLOCK", Source: "local", Applied: "deny", Emitted: true, Refused: true, WriteState: "complete"}
	for _, f := range []Filters{{}, {Attention: true}} {
		result := listQuery(t, f, "", blocked)
		if len(result.Items) != 1 || result.Items[0].Kind != "prompt" || result.Items[0].Status != "blocked" {
			t.Fatalf("blocked prompt lost from the list: %+v", result.Items)
		}
		if g := groupFor(t, result, "turn"); g.Prompt.Text != "delete prod" || g.Summary.Blocked != 1 {
			t.Fatalf("group = %+v", g)
		}
	}
	if allowed := listQuery(t, Filters{}, "", typedPromptRecord("p", "turn", "fine", 0)); len(allowed.Items) != 0 || len(allowed.Groups) != 1 {
		t.Fatalf("an allowed prompt became a line: %+v", allowed)
	}
}

func TestListStatusPrecedence(t *testing.T) {
	g := func(verdict, applied string, emitted, refused bool, write string) trace.GovernanceEvidence {
		return trace.GovernanceEvidence{Verdict: verdict, Applied: applied, Emitted: emitted, Refused: refused, WriteState: write}
	}
	for _, tc := range []struct {
		name, execution, hook, want string
		governance                  []trace.GovernanceEvidence
	}{
		{"no decision", "succeeded", "", "", nil},
		{"no decision and failed", "failed", "", "failed", nil},
		{"allowed and succeeded", "succeeded", "", "ok", []trace.GovernanceEvidence{g("ALLOW", "allow", false, false, "empty")}},
		{"codex output received", "result_received", "", "", []trace.GovernanceEvidence{g("ALLOW", "allow", false, false, "empty")}},
		{"allowed and failed", "failed", "", "failed", []trace.GovernanceEvidence{g("ALLOW", "allow", false, false, "empty")}},
		{"halted", "prevented", "", "halted", []trace.GovernanceEvidence{g("HALT", "halt", true, true, "complete")}},
		{"blocked", "prevented", "", "blocked", []trace.GovernanceEvidence{g("BLOCK", "deny", true, true, "complete")}},
		{"block torn", "unreported", "", "block_not_applied", []trace.GovernanceEvidence{g("BLOCK", "deny", true, true, "partial")}},
		{"block not emitted", "succeeded", "", "block_not_applied", []trace.GovernanceEvidence{g("BLOCK", "deny", false, true, "failed")}},
		{"conflicting", "unreported", "", "conflicting", []trace.GovernanceEvidence{g("BLOCK", "deny", true, true, "complete"), g("ALLOW", "allow", true, false, "complete")}},
		{"held", "not_observed", "", "held", []trace.GovernanceEvidence{g("REQUIRE_APPROVAL", "ask", true, false, "complete")}},
		{"warning", "succeeded", "", "warning", []trace.GovernanceEvidence{g("CONSTRAIN", "allow", false, false, "empty")}},
		{"unknown", "succeeded", "", "unknown", []trace.GovernanceEvidence{g("SOMETHING_NEW", "", false, false, "")}},
		{"denied by the agent", "unreported", "PermissionDenied", "denied", nil},
		{"halt and observed failure conflict", "failed", "", "conflicting", []trace.GovernanceEvidence{g("HALT", "halt", true, true, "complete")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := Item{Kind: "tool", Execution: tc.execution, Governance: tc.governance}
			if got := status(item, tc.hook == "PermissionDenied"); got != tc.want {
				t.Fatalf("status = %q, want %q", got, tc.want)
			}
		})
	}
	allow := []trace.GovernanceEvidence{g("ALLOW", "allow", false, false, "empty")}
	for _, tc := range []struct {
		name, execution, want string
		governance            []trace.GovernanceEvidence
		conflicts             []string
	}{
		{"conflicting outcomes, no decision", "unreported", "conflicting", nil, []string{"execution outcomes"}},
		{"conflicting outcomes, allowed", "unreported", "conflicting", allow, []string{"execution outcomes"}},
		{"halt with conflicting outcomes", "unreported", "conflicting", []trace.GovernanceEvidence{g("HALT", "halt", true, true, "complete")}, []string{"execution outcomes"}},
		{"label conflicts are not a decision", "succeeded", "ok", allow, []string{"tool labels"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := Item{Kind: "tool", Execution: tc.execution, Governance: tc.governance, Conflicts: tc.conflicts}
			if got := status(item, false); got != tc.want {
				t.Fatalf("status = %q, want %q", got, tc.want)
			}
		})
	}
}

// bookkeeping is a record a hook invocation writes beside its main one, in the
// kind the hook table names rather than the mapped event's.
func bookkeeping(stage, kind, hook, invocation, turn string, offset time.Duration) trace.Record {
	r := hookRecord(kind, hook, invocation, turn, offset)
	r.Stage = stage
	delete(r.Activity.Labels, trace.LabelPromptID)
	return r
}

func TestListOneHookCallSplitAcrossKindsIsOneMarker(t *testing.T) {
	// A real /compact: PreCompact's main record is an observation carrying the
	// trigger, while its scope, observed and hook.in records say lifecycle.
	records := []trace.Record{
		typedPromptRecord("p", "turn", "compact now", 0),
		bookkeeping("hook.in", "lifecycle", "PreCompact", "pc", "", time.Second),
		bookkeeping("activity.scope", "lifecycle", "PreCompact", "pc", "turn", time.Second),
		bookkeeping("activity.observed", "lifecycle", "PreCompact", "pc", "turn", time.Second),
		label(hookRecord("observation", "PreCompact", "pc", "turn", time.Second), trace.LabelTrigger, "manual"),
	}
	result := listQuery(t, Filters{}, "", records...)
	var markers []Marker
	for _, item := range result.Items {
		if item.Marker != nil {
			markers = append(markers, *item.Marker)
		}
	}
	if !reflect.DeepEqual(markers, []Marker{{Kind: "compact", Trigger: "manual"}}) {
		t.Fatalf("one compaction must be one marker carrying its trigger: %+v", result.Items)
	}

	// Recorded before labels: the hook.in record (lifecycle) is the only one
	// naming the hook, and the unlabelled main record (observation) names none.
	in := bookkeeping("hook.in", "lifecycle", "PreCompact", "old", "", time.Second)
	in.EventType, in.Activity.Labels = "PreCompact", nil
	scope := bookkeeping("activity.scope", "lifecycle", "PreCompact", "old", "turn", time.Second)
	scope.Activity.Labels = nil
	local := hookRecord("observation", "PreCompact", "old", "turn", time.Second)
	local.Activity.Labels = nil
	legacy := listQuery(t, Filters{}, "", typedPromptRecord("p", "turn", "compact now", 0), in, scope, local)
	if len(legacy.Items) != 1 || legacy.Items[0].Marker == nil || legacy.Items[0].Marker.Kind != "compact" {
		t.Fatalf("an older compaction keeps its one marker: %+v", legacy.Items)
	}
}

func TestListCompactionReloadFeedsSessionDetails(t *testing.T) {
	file := func(invocation, path, reason string, offset time.Duration) trace.Record {
		return label(hookRecord("observation", "InstructionsLoaded", invocation, "", offset),
			trace.LabelSettingsFile, path, trace.LabelMemoryType, "User", trace.LabelLoadReason, reason)
	}
	result := listQuery(t, Filters{}, "",
		file("start", "~/.claude/CLAUDE.md", "session_start", 0),
		typedPromptRecord("p", "turn", "go", time.Second),
		file("again", "~/.claude/CLAUDE.md", "compact", time.Minute),
		file("rule", "~/.claude/rules/a.md", "compact", time.Minute),
	)
	for _, item := range result.Items {
		if item.Marker != nil {
			t.Fatalf("files reloaded after a compaction are not new: %+v", item)
		}
	}
	want := []InstructionFile{{Path: "~/.claude/CLAUDE.md", MemoryType: "User"}, {Path: "~/.claude/rules/a.md", MemoryType: "User"}}
	if !reflect.DeepEqual(result.Session.InstructionFiles, want) {
		t.Fatalf("session instruction files = %+v, want %+v", result.Session.InstructionFiles, want)
	}
}

func TestListTypedPromptAfterASystemReminderIsTheDevelopers(t *testing.T) {
	cases := []struct {
		name, text string
		want       Prompt
	}{
		{"reminder then typed text", "<system-reminder>\nYou are operating in a git worktree.\n</system-reminder>\n\n\nrun echo hi",
			Prompt{State: "captured", Text: "run echo hi"}},
		{"two reminders then typed text", "<system-reminder>a</system-reminder>\n<system-reminder>b</system-reminder>\nship it",
			Prompt{State: "captured", Text: "ship it"}},
		{"only a reminder", "<system-reminder>\nnothing typed\n</system-reminder>", Prompt{State: "injected"}},
		{"a task notification", "<task-notification>done</task-notification>", Prompt{State: "injected"}},
		{"the developer's project message", `<wake reason="mention"><project id="c"><thread ts="t"><message trigger="true" from="human" trust="principal">ship it</message></thread></project></wake>`,
			Prompt{State: "captured", Text: "ship it"}},
		{"another Claude's project message", `<wake reason="mention"><project id="c"><thread ts="t"><message trigger="true" from="agent" trust="relay">ship it</message></thread></project></wake>`,
			Prompt{State: "injected"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := listQuery(t, Filters{}, "", typedPromptRecord("p", "turn", tc.text, 0), actionRecord("c", "turn", time.Second, "succeeded"))
			got := groupFor(t, result, "turn").Prompt
			if got == nil {
				t.Fatal("no prompt")
			}
			// A shown prompt names its activity; an injected one names none.
			if named := got.ActivityID != ""; named != (tc.want.State == "captured") {
				t.Fatalf("prompt activity id = %q for state %s", got.ActivityID, got.State)
			}
			shown := *got
			shown.ActivityID = ""
			if !reflect.DeepEqual(shown, tc.want) {
				t.Fatalf("prompt = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// wireGroup is a list result's group for turn as the JSON document carries it.
func wireGroup(t *testing.T, r Result, turn string) map[string]any {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Groups []map[string]any `json:"groups"`
	}
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, g := range doc.Groups {
		if g["turn_id"] == turn {
			return g
		}
	}
	t.Fatalf("no wire group for turn %q in %s", turn, raw)
	return nil
}

func wireEntry(t *testing.T, g map[string]any, kind string) map[string]any {
	t.Helper()
	entries, _ := g["entries"].([]any)
	for _, e := range entries {
		if entry, _ := e.(map[string]any); entry["kind"] == kind {
			return entry
		}
	}
	t.Fatalf("no %s entry in %v", kind, g["entries"])
	return nil
}

// Text the list cut says so on the wire, so the reader can open the activity
// for the full text; text it kept whole carries no truncated key at all.
func TestListCutTextIsMarkedOnTheWire(t *testing.T) {
	long, short := strings.Repeat("word ", 600), strings.Repeat("word ", 200) // 3000 and 1000 bytes
	activities := listActivities(t, "",
		typedPromptRecord("p-long", "long", long, 0),
		content(hookRecord("observation", "MessageDisplay", "m-long", "long", time.Second), true, trace.ContentMessage, strings.Repeat("note ", 400)),
		stopTurn("stop-long", "long", long, 10*time.Second),
		typedPromptRecord("p-short", "short", "a short prompt", time.Minute),
		content(hookRecord("observation", "MessageDisplay", "m-short", "short", time.Minute+time.Second), true, trace.ContentMessage, "Working on it."),
		stopTurn("stop-short", "short", short, time.Minute+10*time.Second),
	)
	prompts := map[string]string{}
	for _, a := range activities {
		if a.role == rolePrompt {
			prompts[a.Item.TurnID] = a.Item.ID
		}
	}
	result, err := Query(context.Background(), testScope, "snapshot", activities, Filters{}, "", false)
	if err != nil {
		t.Fatal(err)
	}

	cut := wireGroup(t, result, "long")
	prompt, _ := cut["prompt"].(map[string]any)
	if prompt["truncated"] != true || prompt["activity_id"] != prompts["long"] || prompts["long"] == "" {
		t.Fatalf("cut prompt on the wire = %v, want truncated and activity_id %s", prompt, prompts["long"])
	}
	if text, _ := prompt["text"].(string); len(text) > promptTextBytes {
		t.Fatalf("cut prompt text is %d bytes", len(text))
	}
	for _, kind := range []string{"message", "reply"} {
		if e := wireEntry(t, cut, kind); e["truncated"] != true {
			t.Fatalf("cut %s on the wire = %v, want truncated", kind, e)
		}
	}

	whole := wireGroup(t, result, "short")
	prompt, _ = whole["prompt"].(map[string]any)
	if _, has := prompt["truncated"]; has || prompt["activity_id"] != prompts["short"] || prompts["short"] == "" {
		t.Fatalf("whole prompt on the wire = %v, want no truncated and activity_id %s", prompt, prompts["short"])
	}
	for _, kind := range []string{"message", "reply"} {
		if e := wireEntry(t, whole, kind); e["truncated"] != nil {
			t.Fatalf("whole %s on the wire = %v, want no truncated key", kind, e)
		}
	}
	if reply := wireEntry(t, whole, "reply"); reply["text"] != strings.TrimSpace(short) {
		t.Fatalf("whole reply text changed: %q", reply["text"])
	}
	if _, has := whole["omitted_messages"]; has {
		t.Fatalf("a turn that dropped nothing names omitted_messages: %v", whole)
	}
}

// A body longer than the list keeps is cut even when cleaning shrinks what
// is left below the cap: the reader still has text to open.
func TestListTextCutBeforeCleaningIsMarked(t *testing.T) {
	spaced := "start" + strings.Repeat(" ", 12000) + "end"
	result := listQuery(t, Filters{}, "", typedPromptRecord("p", "turn", "x", 0), stopTurn("stop", "turn", spaced, time.Second))
	g := groupFor(t, result, "turn")
	if len(g.Entries) != 1 || !g.Entries[0].Truncated || strings.Contains(g.Entries[0].Text, "end") {
		t.Fatalf("entries = %+v", g.Entries)
	}
}

// A turn past the message cap keeps the earliest messages and says how many
// it left out, on the wire.
func TestListTurnCountsOmittedMessages(t *testing.T) {
	records := []trace.Record{typedPromptRecord("p", "chatty", "talk a lot", 0)}
	for i := range 60 {
		records = append(records, content(hookRecord("observation", "MessageDisplay", "m"+strconv.Itoa(i), "chatty", time.Duration(i+1)*time.Second), true, trace.ContentMessage, "step "+strconv.Itoa(i)))
	}
	records = append(records, stopTurn("stop", "chatty", "All done.", 2*time.Minute))
	result := listQuery(t, Filters{}, "", records...)
	g := wireGroup(t, result, "chatty")
	if g["omitted_messages"] != float64(10) {
		t.Fatalf("omitted_messages = %v, want 10", g["omitted_messages"])
	}
	entries, _ := g["entries"].([]any)
	if len(entries) != maxMessageEntries+1 {
		t.Fatalf("entries = %d, want %d messages and the reply", len(entries), maxMessageEntries)
	}
	if last, _ := entries[maxMessageEntries-1].(map[string]any); last["text"] != "step 49" {
		t.Fatalf("last kept message = %v, want the 50th", last)
	}
}

// A long page holds what the short ones it stands for hold, in one piece, and
// either size goes on where the other stopped.
func TestQuerySizedPagesHoldTheSameLines(t *testing.T) {
	var records []trace.Record
	for i := range 130 {
		turn := fmt.Sprintf("turn-%d", i/40)
		if i%40 == 0 {
			records = append(records, typedPromptRecord(fmt.Sprintf("prompt-%d", i), turn, fmt.Sprintf("step %d", i), time.Duration(i*10)*time.Second))
		}
		records = append(records, actionRecord(fmt.Sprintf("call-%d", i), turn, time.Duration(i*10+1)*time.Second, "succeeded"))
	}
	activities := listActivities(t, "", records...)
	walk := func(sizes ...int) (ids []string) {
		cursor, fromEnd := "", true
		for i := 0; ; i++ {
			size := sizes[min(i, len(sizes)-1)]
			page, err := QuerySized(t.Context(), testScope, "snapshot", activities, Filters{}, cursor, fromEnd, size)
			if err != nil {
				t.Fatal(err)
			}
			if page.Page.Size != size || len(page.Items) > size || page.Page.Total != 130 {
				t.Fatalf("page %+v with %d items, asked for %d", page.Page, len(page.Items), size)
			}
			var older []string
			for _, item := range page.Items {
				older = append(older, item.ID)
			}
			ids = append(older, ids...)
			if cursor, fromEnd = page.Page.PreviousCursor, false; cursor == "" {
				return ids
			}
		}
	}
	want := walk(PageSize)
	if len(want) != 130 {
		t.Fatalf("%d lines", len(want))
	}
	for _, sizes := range [][]int{{MaxPageSize}, {PageSize, MaxPageSize}, {60, PageSize, 90}} {
		if got := walk(sizes...); !slices.Equal(got, want) {
			t.Errorf("sizes %v: %d lines in another order", sizes, len(got))
		}
	}
	for _, size := range []int{0, PageSize - 1, MaxPageSize + 1} {
		if _, err := QuerySized(t.Context(), testScope, "snapshot", activities, Filters{}, "", true, size); err == nil {
			t.Errorf("size %d was accepted", size)
		}
	}
}

// The list names every file of a patch, also those after its preview ends.
func TestListNamesEveryPatchedFile(t *testing.T) {
	b, _ := NewBuilder(testScope, Options{BodyLimit: 512, ListOnly: true})
	patch := "*** Begin Patch\n*** Add File: src/a.ts\n" + strings.Repeat("+line\n", 400) +
		"*** Update File: src/b.ts\n*** Move to: src/new.ts\n@@\n-*** Delete File: fake.ts\n+x\n*** Update File: src/a.ts\n@@\n-a\n+b\n*** Delete File: src/c.ts\n*** End Patch"
	add := func(id, tool string) {
		input, err := json.Marshal(map[string]string{"command": patch})
		if err != nil {
			t.Fatal(err)
		}
		r := toolRecord("codex", id, id, "result_received")
		r.Activity.Tool = tool
		f := trace.CaptureField(string(input), true, true)
		r.Activity.Content = map[string]trace.ContentAvailability{"input": f.Availability()}
		r.Detail = map[string]any{"content": map[string]trace.ContentField{"input": f}}
		if err := b.Add(id, r); err != nil {
			t.Fatal(err)
		}
	}
	add("1", "apply_patch")
	add("2", "Bash")
	acts, err := b.Build(context.Background())
	if err != nil || len(acts) != 2 {
		t.Fatalf("%d activities, %v", len(acts), err)
	}
	for _, a := range acts {
		var want []string
		if a.Item.Tool == "apply_patch" {
			want = []string{"src/a.ts", "src/new.ts", "src/c.ts"}
		}
		if !slices.Equal(a.Item.ChangedFiles, want) {
			t.Errorf("%s changed %q, want %q", a.Item.Tool, a.Item.ChangedFiles, want)
		}
	}
}
