package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// wrongTrace points the trace at a fresh directory and returns a reader of
// its check.label records.
func wrongTrace(t *testing.T) func() []trace.Record {
	t.Helper()
	approvalsigtest.Confirmed(t, false)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir, Proc: "hook"}))
	return func() []trace.Record {
		t.Helper()
		recs, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == trace.StageCheckLabel })
		if err != nil {
			t.Fatal(err)
		}
		return recs
	}
}

// earnedBytes is the measured-mode file as it stands, "" when absent.
func earnedBytes(t *testing.T) string {
	t.Helper()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(store.Dir(home), earned.FileName))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

// chatLabels are the chat labels among recs; it fails on any label a count
// reads (CheckLabelOf).
func chatLabels(t *testing.T, recs []trace.Record) []constraints.CheckLabel {
	t.Helper()
	var out []constraints.CheckLabel
	for _, r := range recs {
		if l, ok := constraints.CheckLabelOf(r); ok {
			t.Fatalf("a chat reply wrote a counted label: %+v", l)
		}
		if l, ok := constraints.ChatWrongLabelOf(r); ok {
			out = append(out, l)
		}
	}
	return out
}

// "Action N: Wrong" records a label for each check that held the action and
// nothing else: the question stays open, the action stays held, no check's
// mode changes, and the developer then answers it as before.
func TestCatalystWrongThenAllowOnce(t *testing.T) {
	read := wrongTrace(t)
	f := newChatHold(t)
	in := f.edit(t, "SENTINEL_CONTENT")
	r, out := f.review(t, in)
	if r != nil {
		t.Fatal("released without an answer")
	}
	label := askedLabel(t, out)
	if !strings.Contains(out, label+`: Wrong\"`) || !strings.Contains(out, "releases nothing") {
		t.Fatalf("the question does not mention the label form: %q", out)
	}
	before := earnedBytes(t)
	consumed, line := replyInChat(t, f.scope, label+": Wrong")
	if !consumed || !strings.Contains(line, "recorded the developer's label that "+label) || !strings.Contains(line, "releases nothing") ||
		!strings.Contains(line, "The action stays held") {
		t.Fatalf("wrong = %v, %q", consumed, line)
	}
	labels := chatLabels(t, read())
	if len(labels) == 0 {
		t.Fatal("no chat label was traced")
	}
	state, _ := constraints.Load(f.scope)
	open := constraints.OpenCatalystQuestions(state)
	if len(open) != 1 || open[0].Label() != label || len(state.CatalystChat.Receipts) != 0 || len(state.CatalystChat.Wrong) != 1 {
		t.Fatalf("after the label: open %+v, receipts %+v, labels %+v", open, state.CatalystChat.Receipts, state.CatalystChat.Wrong)
	}
	for i, l := range labels {
		if l.Check != open[0].Held[i].Check || l.Rule != open[0].Held[i].Rule || l.OccurrenceID != state.CatalystChat.Wrong[0].IDs[i] || l.Tool != "Write" {
			t.Fatalf("label %d = %+v, held %+v", i, l, open[0].Held)
		}
	}
	if raw, _ := json.Marshal(read()); bytes.Contains(raw, []byte("SENTINEL")) {
		t.Fatalf("the label carries content: %s", raw)
	}
	if r, out := f.review(t, in); r != nil || askedLabel(t, out) != label {
		t.Fatalf("after the label the retry = %v, %q; want it held as %s", r, out, label)
	}
	if after := earnedBytes(t); after != before {
		t.Fatalf("the label changed the measured modes: %q -> %q", before, after)
	}
	// The same label again, or the prompt redelivered, records nothing more.
	if consumed, line := replyInChat(t, f.scope, strings.ToLower(label)+": wrong."); !consumed || !strings.Contains(line, "already recorded") {
		t.Fatalf("repeat = %v, %q", consumed, line)
	}
	if n := len(chatLabels(t, read())); n != len(labels) {
		t.Fatalf("%d labels after a repeat, want %d", n, len(labels))
	}
	if consumed, line := replyInChat(t, f.scope, label+": Allow once"); !consumed || !strings.Contains(line, "recorded the developer's Allow once for "+label) {
		t.Fatalf("allow once after the label = %v, %q", consumed, line)
	}
	if r, _ := f.review(t, in); r == nil {
		t.Fatal("the answer after the label did not release the retry")
	}
	if r, _ := f.review(t, in); r != nil {
		t.Fatal("the label added a second release")
	}
}

// Answered first, the question is labelled by its number; the answer
// stands and releases exactly what it did.
func TestCatalystAllowOnceThenWrong(t *testing.T) {
	read := wrongTrace(t)
	f := newChatHold(t)
	in := f.edit(t, "example")
	label := f.held(t, in)
	if consumed, line := replyInChat(t, f.scope, label+": Allow once"); !consumed || !strings.Contains(line, "recorded the developer's Allow once") {
		t.Fatalf("answer = %v, %q", consumed, line)
	}
	consumed, line := replyInChat(t, f.scope, label+": Wrong")
	if !consumed || !strings.Contains(line, "recorded the developer's label that "+label) || !strings.Contains(line, "earlier answer to it stands") {
		t.Fatalf("wrong after the answer = %v, %q", consumed, line)
	}
	if len(chatLabels(t, read())) == 0 {
		t.Fatal("no chat label was traced")
	}
	if r, _ := f.review(t, in); r == nil {
		t.Fatal("the label undid the answer")
	}
	if r, _ := f.review(t, in); r != nil {
		t.Fatal("the label added a second release")
	}
	// A No given after a label is recorded as before.
	other := f.edit(t, "other")
	next := f.held(t, other)
	if consumed, _ := replyInChat(t, f.scope, next+": Wrong"); !consumed {
		t.Fatal("the second label was not taken")
	}
	if consumed, line := replyInChat(t, f.scope, next+": No"); !consumed || !strings.Contains(line, "recorded the developer's No for "+next) {
		t.Fatalf("no after the label = %v, %q", consumed, line)
	}
}

// Only the developer's typed, trusted main-session prompt labels a hold.
func TestCatalystWrongNeedsTheDevelopersPrompt(t *testing.T) {
	read := wrongTrace(t)
	f := newChatHold(t)
	in := f.edit(t, "example")
	label := f.held(t, in)
	for name, tc := range map[string]struct {
		event   string
		trusted bool
	}{
		"untrusted origin":  {"event-1", false},
		"no provider event": {"", true},
	} {
		consumed, line := replyInChatAs(t, f.scope, label+": Wrong", tc.event, tc.trusted, nil)
		if !consumed || !strings.Contains(line, "Nothing was recorded") || strings.Contains(line, "recorded the developer's") {
			t.Errorf("%s: %v, %q", name, consumed, line)
		}
	}
	for name, p := range map[string]DeveloperPrompt{
		"sub-agent prompt": {Hook: "UserPromptSubmit", Event: GoalEvent{Scope: f.scope, Prompt: label + ": Wrong", PromptID: "sub", Subagent: true}, Typed: true, Trusted: true},
		"not typed":        {Hook: "UserPromptSubmit", Event: GoalEvent{Scope: f.scope, Prompt: label + ": Wrong", PromptID: "untyped"}, Typed: false, Trusted: true},
	} {
		var out bytes.Buffer
		if _, consumed := HandleDeveloperPrompt(t.Context(), discard(), &out, p); consumed || strings.Contains(out.String(), "recorded the developer's") {
			t.Errorf("%s was taken as a label: %s", name, out.String())
		}
	}
	forged := forgedSessions[0]
	restore := SetSessionProbeForTest(forged.env, forged.ancestors...)
	consumed, line := developerPrompt(t, f.scope, label+": Wrong", "nested")
	restore()
	if !consumed || strings.Contains(line, "recorded the developer's") {
		t.Fatalf("a nested session's label = %v, %q", consumed, line)
	}
	if recs := read(); len(recs) != 0 {
		t.Fatalf("an untrusted prompt traced a label: %+v", recs)
	}
	if state, _ := constraints.Load(f.scope); len(state.CatalystChat.Wrong) != 0 {
		t.Fatalf("an untrusted prompt stored a label: %+v", state.CatalystChat.Wrong)
	}
}

// A number OpenBox has no question for, or one whose goal changed, records
// nothing, and the reply says so.
func TestCatalystWrongForAnExpiredQuestionRecordsNothing(t *testing.T) {
	read := wrongTrace(t)
	f := newChatHold(t)
	label := f.held(t, f.edit(t, "example"))
	if consumed, line := replyInChat(t, f.scope, "Action 999: Wrong"); !consumed || !strings.Contains(line, "Nothing was recorded") {
		t.Fatalf("unknown number = %v, %q", consumed, line)
	}
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		s.Extracted.Goal.Revision++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if consumed, line := replyInChat(t, f.scope, label+": Wrong"); !consumed || !strings.Contains(line, "Nothing was recorded") || strings.Contains(line, "recorded the developer's") {
		t.Fatalf("expired question = %v, %q", consumed, line)
	}
	if recs := read(); len(recs) != 0 {
		t.Fatalf("an expired question traced a label: %+v", recs)
	}
}

// A hard block is unaffected: the label opens no confirmation and
// releases nothing.
func TestCatalystWrongLeavesAHardBlock(t *testing.T) {
	read := wrongTrace(t)
	f := newChatHold(t)
	started := hardBlockConfirmer(t)
	in := f.edit(t, "protected")
	security := selfProtectionHold()
	r, out := f.reviewWith(t, in, security)
	if r != nil {
		t.Fatal("the hard block was released")
	}
	label := askedLabel(t, out)
	if consumed, line := developerPrompt(t, f.scope, label+": Wrong", "typed"); !consumed || !strings.Contains(line, "recorded the developer's label") {
		t.Fatalf("wrong = %v, %q", consumed, line)
	}
	if len(*started) != 0 {
		t.Fatalf("the label opened a confirmation: %v", *started)
	}
	if r, _ := f.reviewWith(t, in, security); r != nil {
		t.Fatal("the label released a hard block")
	}
	labels := chatLabels(t, read())
	if !slices.ContainsFunc(labels, func(l constraints.CheckLabel) bool {
		return l.Check == "security" && l.Rule == "openbox-self-protection"
	}) {
		t.Fatalf("labels = %+v", labels)
	}
}

// The interpreter's reading of a reply as "the hold is wrong" is neither an
// answer nor a label, and a plain yes still answers the one open question.
func TestCatalystInterpretedWrongIsNotADecline(t *testing.T) {
	read := wrongTrace(t)
	f := newChatHold(t)
	in := f.edit(t, "example")
	label := f.held(t, in)
	state, _ := constraints.Load(f.scope)
	id := constraints.OpenCatalystQuestions(state)[0].ID
	client := &lms.Client{Respond: func(_ context.Context, req lms.Request) (lms.Result, error) {
		return json.Marshal(lms.DriftReplyResult{Decision: constraints.DriftAckWrong, QuestionID: id})
	}}
	consumed, line := replyInChatAs(t, f.scope, "that rule makes no sense here", "p1", true, client)
	if !consumed || !strings.Contains(line, label+": Wrong") || !strings.Contains(line, "Nothing was approved or recorded") {
		t.Fatalf("interpreted wrong = %v, %q", consumed, line)
	}
	state, _ = constraints.Load(f.scope)
	if len(state.CatalystChat.Receipts) != 0 || len(state.CatalystChat.Wrong) != 0 || len(read()) != 0 {
		t.Fatalf("an interpreted reply was recorded: %+v", state.CatalystChat)
	}

	g := newChatHold(t)
	plain := g.edit(t, "plain")
	g.held(t, plain)
	if consumed, line := replyInChat(t, g.scope, "yes"); !consumed || !strings.Contains(line, "recorded the developer's Allow once") {
		t.Fatalf("plain yes = %v, %q", consumed, line)
	}
	if r, _ := g.review(t, plain); r == nil {
		t.Fatal("the plain yes did not release the retry")
	}
}

// A number that names an open drift question is left to the drift path.
func TestCatalystWrongLeavesDriftNumbers(t *testing.T) {
	s := constraints.State{SessionID: "s", Extracted: constraints.Memory{Goal: constraints.Goal{Text: "goal", Revision: 1}}}
	if seq, ok := catalystWrongLabel(s, "Action 4: Wrong"); !ok || seq != 4 {
		t.Fatalf("label = %d, %v", seq, ok)
	}
	for _, text := range []string{"Action 4: wrong because", "Action 0: Wrong", "Action 4 Wrong", "wrong"} {
		if _, ok := catalystWrongLabel(s, text); ok {
			t.Errorf("%q was read as the label form", text)
		}
	}
	s.Drift.PendingQuestions = []constraints.DriftPending{{ID: "D-0123456789ABCDEF", Sequence: 4,
		Result: constraints.DriftResult{ActionKey: "k", GoalRevision: 1, Unavailable: true}}}
	if _, ok := catalystWrongLabel(s, "Action 4: Wrong"); ok {
		t.Fatal("a drift question's number was read as a Catalyst label")
	}
	if seq, ok := catalystWrongLabel(s, "Action 5: Wrong"); !ok || seq != 5 {
		t.Fatalf("label = %d, %v", seq, ok)
	}
}
