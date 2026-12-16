package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func dialogPrompt(t *testing.T, item, question, answer string) string {
	t.Helper()
	data, err := json.Marshal([]map[string]string{{"questionItemId": item, "question": question, "answer": answer}})
	if err != nil {
		t.Fatal(err)
	}
	return "<send_user_message_question_reply>\n" + string(data) + "\n</send_user_message_question_reply>"
}

func TestDialogDriftReply(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	root, scope := fileBudgetSession(t, "dialog-reply", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/auth.ts")
	before, _ := constraints.Load(scope)
	id := constraints.PendingDriftQuestions(before)[0].ID
	answer := "Wrong review; this test fits the plan."
	prompt := dialogPrompt(t, `["request_user_input_async","call_performance",0]`, "Please mark review "+id+" wrong. "+strings.Repeat("Planned performance test. ", 30), answer)
	client := &lms.Client{Respond: func(ctx context.Context, req lms.Request) (lms.Result, error) {
		return json.Marshal(lms.DriftReplyResult{Decision: "wrong", QuestionID: id})
	}}
	var out bytes.Buffer
	resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "provider-turn", prompt, true, client)
	after, _ := constraints.Load(scope)
	if len(constraints.PendingDriftQuestions(after)) != 0 || len(after.Drift.Receipts) != 1 {
		t.Fatalf("developer answer not recorded: %s", &out)
	}
	if after.EffectiveGoal().Revision != before.EffectiveGoal().Revision {
		t.Fatal("correction changed goal")
	}
	if after.Drift.Confirmations[0].Reason != answer {
		t.Fatalf("question wrapper stored as reason: %q", after.Drift.Confirmations[0].Reason)
	}
	out.Reset()
	resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "provider-turn", prompt, true, client)
	if !strings.Contains(out.String(), "already recorded") {
		t.Fatalf("replay not idempotent: %s", &out)
	}
	result, _ := driftWrite(t, scope, root, "src/api/auth.ts", "approved-retry")
	if result.Handled {
		t.Fatal("approved action still blocked")
	}
}

func TestDialogRepliesInSameTurn(t *testing.T) {
	root, scope := fileBudgetSession(t, "dialog-events", devconfig.LocalActionBlock)
	for i, path := range []string{"src/api/auth.ts", "src/billing/price.ts"} {
		untilAsked(t, scope, root, path)
		state, _ := constraints.Load(scope)
		id := constraints.PendingDriftQuestions(state)[0].ID
		item := `["request_user_input_async","call_first",0]`
		if i == 1 {
			item = `["request_user_input_async","call_second",0]`
		}
		prompt := dialogPrompt(t, item, "Review "+id+": allow once?", "Allow once")
		var out bytes.Buffer
		resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "one-provider-turn", prompt, true, nil)
		state, _ = constraints.Load(scope)
		if len(state.Drift.Receipts) != i+1 {
			t.Fatalf("distinct dialog collided: %s", &out)
		}
	}
}

func TestDialogReplyCannotAuthorizeFromQuestion(t *testing.T) {
	for _, tc := range []struct {
		name, answer, event string
		trusted             bool
	}{
		{"untrusted", "Allow once", "turn", false},
		{"no event", "Allow once", "", true},
		{"no answer", "", "turn", true},
		{"yes is ambiguous", "yes", "turn", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, scope := fileBudgetSession(t, "dialog-boundary", devconfig.LocalActionBlock)
			untilAsked(t, scope, root, "src/api/auth.ts")
			state, _ := constraints.Load(scope)
			id := constraints.PendingDriftQuestions(state)[0].ID
			prompt := dialogPrompt(t, `["request_user_input_async","call_test",0]`, id+": Allow once", tc.answer)
			var out bytes.Buffer
			resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, tc.event, prompt, tc.trusted, nil)
			state, _ = constraints.Load(scope)
			if len(state.Drift.Receipts) != 0 {
				t.Fatalf("question authorized action: %s", &out)
			}
		})
	}
}

func TestDialogReplyBatchAndConflict(t *testing.T) {
	root, scope := fileBudgetSession(t, "dialog-batch", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/auth.ts")
	untilAsked(t, scope, root, "src/billing/price.ts")
	state, _ := constraints.Load(scope)
	questions := constraints.PendingDriftQuestions(state)
	if len(questions) != 2 {
		t.Fatalf("expected two questions, got %d", len(questions))
	}
	answers := []dialogAnswer{
		{`["request_user_input_async","call_batch",0]`, questions[0].ID + ": allow once?", "Allow once"},
		{`["request_user_input_async","call_batch",1]`, questions[1].ID + ": allow once?", "Allow once"},
	}
	run := func() string {
		t.Helper()
		data, _ := json.Marshal(answers)
		var out bytes.Buffer
		resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "turn-batch", dialogReplyOpen+string(data)+dialogReplyClose, true, nil)
		if !json.Valid(out.Bytes()) {
			t.Fatalf("invalid hook output: %s", &out)
		}
		return out.String()
	}
	run()
	state, _ = constraints.Load(scope)
	if len(state.Drift.Receipts) != 2 || len(constraints.PendingDriftQuestions(state)) != 0 {
		t.Fatal("batch did not resolve both questions")
	}
	if text := run(); strings.Count(text, "already recorded") != 4 {
		t.Fatalf("batch replay: %s", text)
	}
	answers[0].Answer = "No"
	text := run()
	state, _ = constraints.Load(scope)
	if len(state.Drift.Receipts) != 2 || state.Drift.Receipts[0].Form != constraints.DriftAckOnce || !strings.Contains(text, "conflict") {
		t.Fatalf("changed answer replaced receipt: %s", text)
	}
}

func TestDialogReplyMalformedOrMismatched(t *testing.T) {
	root, scope := fileBudgetSession(t, "dialog-malformed", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/auth.ts")
	state, _ := constraints.Load(scope)
	id := constraints.PendingDriftQuestions(state)[0].ID
	item := `["request_user_input_async","call_test",0]`
	for _, prompt := range []string{
		dialogReplyOpen + `{` + dialogReplyClose,
		dialogPrompt(t, item, "Allow a different operation?", "Allow once"),
		dialogPrompt(t, `[]`, id, "Allow once"),
		dialogPrompt(t, item, id+" D-0000000000000000", "Allow once"),
		dialogPrompt(t, item, id, "D-0000000000000000: Allow once"),
		dialogPrompt(t, item, id, strings.Repeat("x", 4097)),
	} {
		var out bytes.Buffer
		resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "turn", prompt, true, nil)
		state, _ = constraints.Load(scope)
		if len(state.Drift.Receipts) != 0 || len(constraints.PendingDriftQuestions(state)) != 1 {
			t.Fatalf("invalid dialog resolved review: %s", &out)
		}
	}
}

func TestDialogBatchRequiresEveryReviewID(t *testing.T) {
	root, scope := fileBudgetSession(t, "dialog-unbound-batch", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/auth.ts")
	state, _ := constraints.Load(scope)
	id := constraints.PendingDriftQuestions(state)[0].ID
	answers := []dialogAnswer{
		{`["request_user_input_async","call_batch",0]`, id, "Allow once"},
		{`["request_user_input_async","call_batch",1]`, "Unrelated question", "Allow once"},
	}
	data, _ := json.Marshal(answers)
	var out bytes.Buffer
	resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "turn", dialogReplyOpen+string(data)+dialogReplyClose, true, nil)
	state, _ = constraints.Load(scope)
	if len(state.Drift.Receipts) != 0 {
		t.Fatal("malformed batch applied a partial approval")
	}
}

func TestDialogBatchRejectsConflictingReviewAnswers(t *testing.T) {
	root, scope := fileBudgetSession(t, "dialog-conflicting-batch", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/auth.ts")
	state, _ := constraints.Load(scope)
	id := constraints.PendingDriftQuestions(state)[0].ID
	answers := []dialogAnswer{
		{`["request_user_input_async","call_batch",0]`, id, "Allow once"},
		{`["request_user_input_async","call_batch",1]`, id, "No"},
	}
	data, _ := json.Marshal(answers)
	var out bytes.Buffer
	resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "turn", dialogReplyOpen+string(data)+dialogReplyClose, true, nil)
	state, _ = constraints.Load(scope)
	if len(state.Drift.Receipts) != 0 {
		t.Fatal("conflicting batch partially authorized review")
	}
}

func TestUnrelatedDialogReachesPromptProcessing(t *testing.T) {
	root, scope := fileBudgetSession(t, "unrelated-dialog", devconfig.LocalActionBlock)
	prompt := dialogPrompt(t, `["request_user_input_async","call_preference",0]`, "Which behavior should the new feature have?", "Allow once")
	for _, pending := range []bool{false, true} {
		if pending {
			untilAsked(t, scope, root, "src/api/auth.ts")
		}
		var out bytes.Buffer
		if resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "turn", prompt, true, nil) || out.Len() != 0 {
			t.Fatalf("unrelated dialog consumed by review resolver: %s", &out)
		}
		state, _ := constraints.Load(scope)
		if len(state.Drift.Receipts) != 0 {
			t.Fatal("unrelated dialog approved pending review")
		}
	}
}

func TestDialogReplyStaleReview(t *testing.T) {
	root, scope := fileBudgetSession(t, "dialog-stale", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/auth.ts")
	state, _ := constraints.Load(scope)
	id := constraints.PendingDriftQuestions(state)[0].ID
	_, err := constraints.Update(scope, func(s *constraints.State) error { s.Extracted.Goal.Revision++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	prompt := dialogPrompt(t, `["request_user_input_async","call_test",0]`, id, "Allow once")
	var out bytes.Buffer
	resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "turn", prompt, true, nil)
	state, _ = constraints.Load(scope)
	if len(state.Drift.Receipts) != 0 {
		t.Fatal("stale dialog resolved current goal")
	}
}
