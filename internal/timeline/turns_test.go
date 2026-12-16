package timeline

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func promptRecord(turn, text string, capture bool, at time.Time) trace.Record {
	r := trace.ActivityRecord("prompt", "hook", at)
	r.TS = at
	r.SessionRef = testScope
	r.Provider = "codex"
	r.HookInvocationID = "prompt-" + turn
	r.Correlation = &trace.Correlation{TurnID: turn, ThreadID: "thread"}
	field := trace.CaptureField(text, capture, true)
	r.Activity.Content = map[string]trace.ContentAvailability{"prompt": field.Availability()}
	r.Detail = map[string]any{"content": map[string]trace.ContentField{"prompt": field}}
	return r
}

func turnTool(turn, tool, call string, at time.Time) trace.Record {
	r := toolRecord("codex", call, "tool-"+call, "succeeded")
	r.Correlation.TurnID = turn
	r.Activity.Tool = tool
	r.OccurredAt, r.TS = at, at
	return r
}

func turnActivities(t *testing.T, records ...trace.Record) []Activity {
	t.Helper()
	b, err := NewBuilder(testScope, Options{BodyLimit: 512, ListOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range records {
		if err = b.Add("e"+strconv.Itoa(i), r); err != nil {
			t.Fatal(err)
		}
	}
	items, err := b.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func TestTurnsSummarizePromptExcerptAndToolCounts(t *testing.T) {
	long := strings.Repeat("é", 150) // multi-byte runes: the cut must land on a rune boundary
	items := turnActivities(t,
		promptRecord("t1", long, true, testTime),
		turnTool("t1", "Edit", "c1", testTime.Add(time.Second)),
		turnTool("t1", "Edit", "c2", testTime.Add(2*time.Second)),
		turnTool("t1", "Bash", "c3", testTime.Add(3*time.Second)),
		promptRecord("t2", "short prompt", true, testTime.Add(time.Minute)),
	)
	turns, missing, err := Turns(context.Background(), items, []string{"t1", "t2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 0 || len(turns) != 2 {
		t.Fatalf("turns=%+v missing=%v", turns, missing)
	}
	t1 := turns[0]
	if t1.TurnID != "t1" || t1.Prompt.State != "captured" || !t1.Prompt.Truncated {
		t.Fatalf("t1 prompt: %+v", t1.Prompt)
	}
	if got := []rune(t1.Prompt.Value); len(got) != TurnPromptRunes || string(got) != strings.Repeat("é", TurnPromptRunes) {
		t.Fatalf("excerpt not cut to %d runes: %q", TurnPromptRunes, t1.Prompt.Value)
	}
	if len(t1.Tools) != 2 || t1.Tools[0] != (ToolCount{Name: "Edit", Count: 2}) || t1.Tools[1] != (ToolCount{Name: "Bash", Count: 1}) {
		t.Fatalf("tools: %+v", t1.Tools)
	}
	if !t1.StartedAt.Equal(testTime) || len(t1.ActivityIDs) != 4 {
		t.Fatalf("started=%v activities=%v", t1.StartedAt, t1.ActivityIDs)
	}
	if turns[1].Prompt.Value != "short prompt" || turns[1].Prompt.Truncated || len(turns[1].Tools) != 0 {
		t.Fatalf("t2: %+v", turns[1])
	}
}

func TestTurnsNeverExposePromptTextWhenCaptureIsOff(t *testing.T) {
	items := turnActivities(t,
		promptRecord("t1", "secret plan text", false, testTime),
		turnTool("t1", "Read", "c1", testTime.Add(time.Second)),
	)
	turns, _, err := Turns(context.Background(), items, []string{"t1"})
	if err != nil {
		t.Fatal(err)
	}
	p := turns[0].Prompt
	if p.Value != "" || p.State == "captured" || p.State == "" {
		t.Fatalf("capture-off prompt leaked or unlabelled: %+v", p)
	}
	if len(turns[0].Tools) != 1 || turns[0].Tools[0].Name != "Read" {
		t.Fatalf("tools must still show with capture off: %+v", turns[0].Tools)
	}
}

func TestTurnsReportMissingAndTurnsWithoutPrompt(t *testing.T) {
	items := turnActivities(t, turnTool("t1", "Bash", "c1", testTime))
	turns, missing, err := Turns(context.Background(), items, []string{"t1", "gone", "t1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 || turns[0].Prompt.State != "not_recorded" || turns[0].Prompt.Value != "" {
		t.Fatalf("tool-only turn: %+v", turns)
	}
	if len(missing) != 1 || missing[0] != "gone" {
		t.Fatalf("missing: %v", missing)
	}
}

func TestTurnsRejectInvalidRequests(t *testing.T) {
	for name, ids := range map[string][]string{
		"empty":    {},
		"blank id": {""},
		"newline":  {"a\nb"},
		"too long": {strings.Repeat("x", 513)},
		"too many": strings.Split(strings.Repeat("x,", MaxTurnIDs)+"y", ","),
	} {
		if _, _, err := Turns(context.Background(), nil, ids); !errors.As(err, new(*Error)) {
			t.Fatalf("%s: want invalid_query, got %v", name, err)
		}
	}
}

func TestTurnsNameToolsLabelledOnlyByALaterRecord(t *testing.T) {
	pre := turnTool("t1", "", "c1", testTime)
	pre.Activity.Execution = "started"
	post := turnTool("t1", "Write", "c1", testTime.Add(time.Second))
	post.HookInvocationID = pre.HookInvocationID
	turns, _, err := Turns(context.Background(), turnActivities(t, pre, post), []string{"t1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(turns[0].Tools) != 1 || turns[0].Tools[0] != (ToolCount{Name: "Write", Count: 1}) {
		t.Fatalf("tool label from the later record lost: %+v", turns[0].Tools)
	}
}

// The excerpt is "what you asked", so it may only ever be the prompt field,
// never another captured field that happened to fill the list preview.
func TestTurnsNeverShowANonPromptPreviewAsThePrompt(t *testing.T) {
	r := promptRecord("t1", "", true, testTime)
	other := trace.CaptureField("assistant reply text", true, true)
	prompt := trace.ContentField{State: "captured"} // captured, but no value retained
	r.Activity.Content = map[string]trace.ContentAvailability{"prompt": prompt.Availability(), "output": other.Availability()}
	r.Detail = map[string]any{"content": map[string]trace.ContentField{"prompt": prompt, "output": other}}
	turns, _, err := Turns(context.Background(), turnActivities(t, r), []string{"t1"})
	if err != nil {
		t.Fatal(err)
	}
	if p := turns[0].Prompt; p.Value != "" || p.State == "captured" {
		t.Fatalf("non-prompt preview shown as the prompt: %+v", p)
	}
}
