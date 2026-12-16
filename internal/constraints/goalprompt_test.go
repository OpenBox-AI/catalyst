package constraints

import (
	"bytes"
	"os"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func goalActivityRows(recs []trace.Record) []trace.Record {
	var out []trace.Record
	for _, r := range recs {
		if r.Stage == "activity.goal" {
			out = append(out, r)
		}
	}
	return out
}

func applyGoal(t *testing.T, scope Scope, rev int) {
	t.Helper()
	if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "rework the login page"}) {
		t.Fatal("not applied")
	}
}

func goalTurn(t *testing.T, r trace.Record) (turn, label string) {
	t.Helper()
	if r.Correlation != nil {
		turn = r.Correlation.TurnID
	}
	if r.Activity != nil {
		label = r.Activity.Labels[trace.LabelPromptID]
	}
	return turn, label
}

// The goal row names the prompt it came from, so a reader can put the goal
// in that prompt's turn; the id is gone with the pending extraction.
func TestGoalRecordCarriesTheOriginatingPromptID(t *testing.T) {
	isolate(t)
	read := timelineTrace(t, true)
	scope := sc("goal-prompt-id")
	if _, err := QueueIntent(scope, "prompt-older", "fix the build", "fix the build", IntentSourcePrompt, false); err != nil {
		t.Fatal(err)
	}
	rev, err := QueueIntent(scope, "prompt-newest", "please rework the login page", "please rework the login page", IntentSourcePrompt, false)
	if err != nil {
		t.Fatal(err)
	}
	applyGoal(t, scope, rev)
	rows := goalActivityRows(read())
	if len(rows) != 1 {
		t.Fatalf("goal records = %d", len(rows))
	}
	if turn, label := goalTurn(t, rows[0]); turn != "prompt-newest" || label != "prompt-newest" {
		t.Fatalf("goal record turn=%q label=%q, want the newest prompt", turn, label)
	}
	s, err := Load(scope)
	if err != nil || s.PendingExtraction != nil {
		t.Fatalf("pending extraction kept after apply: %+v err=%v", s.PendingExtraction, err)
	}
}

// A prompt queued without an id replaces the earlier prompt as the newest,
// so the goal row must not borrow the earlier prompt's id.
func TestGoalRecordNeverCarriesAStalePromptID(t *testing.T) {
	isolate(t)
	read := timelineTrace(t, true)
	scope := sc("goal-prompt-stale")
	if _, err := QueueIntent(scope, "prompt-first", "fix the build", "fix the build", IntentSourcePrompt, false); err != nil {
		t.Fatal(err)
	}
	rev := mustQueue(t, scope.SessionID, "please rework the login page")
	applyGoal(t, scope, rev)
	rows := goalActivityRows(read())
	if len(rows) != 1 {
		t.Fatalf("goal records = %d", len(rows))
	}
	if turn, label := goalTurn(t, rows[0]); turn != "" || label != "" {
		t.Fatalf("goal record carries a stale prompt id: turn=%q label=%q", turn, label)
	}
}

// State written before the pending extraction kept a prompt id still loads
// and applies; its goal row simply names no prompt.
func TestGoalFromStateWithoutPromptIDStillApplies(t *testing.T) {
	isolate(t)
	read := timelineTrace(t, true)
	scope := sc("goal-prompt-legacy")
	rev, err := QueueIntent(scope, "prompt-legacy", "please rework the login page", "please rework the login page", IntentSourcePrompt, false)
	if err != nil {
		t.Fatal(err)
	}
	path := statePath(t, scope)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	legacy := bytes.ReplaceAll(raw, []byte(`"prompt_id":"prompt-legacy",`), nil)
	legacy = bytes.ReplaceAll(legacy, []byte(`,"prompt_id":"prompt-legacy"`), nil)
	if bytes.Equal(legacy, raw) || bytes.Contains(legacy, []byte(`"prompt_id"`)) {
		t.Fatalf("fixture did not remove the prompt id from the stored state: %s", raw)
	}
	if err := os.WriteFile(path, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	applyGoal(t, scope, rev)
	rows := goalActivityRows(read())
	if len(rows) != 1 {
		t.Fatalf("goal records = %d", len(rows))
	}
	if turn, label := goalTurn(t, rows[0]); turn != "" || label != "" {
		t.Fatalf("legacy goal record turn=%q label=%q", turn, label)
	}
}

func TestIntentCaptureSubmittedReadsOnlyGatedTurns(t *testing.T) {
	isolate(t)
	scope := sc("intent-submitted")
	var none *IntentCapture
	if none.Submitted("p") {
		t.Fatal("a nil capture reported a submission")
	}
	if _, err := QueueIntent(scope, "prompt-gated", "rework the login page", "rework the login page", IntentSourcePrompt, false); err != nil {
		t.Fatal(err)
	}
	s, err := Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	before := *s.IntentCapture
	if !s.IntentCapture.Submitted("prompt-gated") || s.IntentCapture.Submitted("prompt-other") || s.IntentCapture.Submitted("") {
		t.Fatal("Submitted does not match the gated turns")
	}
	if s.IntentCapture.PromptKey != before.PromptKey || len(s.IntentCapture.RecentTurns) != len(before.RecentTurns) {
		t.Fatal("Submitted changed the capture")
	}
}
