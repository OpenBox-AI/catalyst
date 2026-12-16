package lms

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

func replyPayload(reply string) DriftReplyPayload {
	return DriftReplyPayload{Goal: "Fix the login page", Reply: reply, Questions: []DriftReplyQuestion{{ID: "D-0123456789ABCDEF", Question: "Updating src/api/auth.ts is outside the recorded login-page area.", Paths: []string{"src/api/auth.ts"}}}}
}

func TestDriftReplyOutputContract(t *testing.T) {
	op, err := Prepare(OpDriftReply, replyPayload("That work already belongs to the plan"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`{"decision":"wrong","question_id":"D-0123456789ABCDEF","scope":""}`, true},
		{`{"decision":"ambiguous","question_id":"","scope":""}`, true},
		{`{"decision":"task","question_id":"D-0123456789ABCDEF","scope":"include src/api/auth.ts in this task"}`, true},
		{`{"decision":"once","question_id":"D-AAAAAAAAAAAAAAAA","scope":""}`, false},
		{`{"decision":"once","question_id":"D-0123456789ABCDEF","scope":"include the whole repo in this task"}`, false},
		{`{"decision":"ambiguous","question_id":"D-0123456789ABCDEF","scope":""}`, true},
		{`{"decision":"task","question_id":"D-0123456789ABCDEF","scope":""}`, false},
		{`{"decision":"approve","question_id":"D-0123456789ABCDEF","scope":""}`, false},
	} {
		_, err := op.Normalize([]byte(tc.raw))
		if (err == nil) != tc.valid {
			t.Errorf("%s: %v", tc.raw, err)
		}
	}
}

// Opt-in real inference uses synthetic task context only. It measures whether
// the configured inference route can interpret replies within the hook budget.
func TestLiveDriftReplies(t *testing.T) {
	if os.Getenv("OPENBOX_TEST_LIVE_DRIFT_REPLY") != "1" {
		t.Skip("opt-in synthetic inference")
	}
	t.Setenv("OPENBOX_HOME", t.TempDir())
	client := &Client{Selection: BuiltinPair(Codex)}
	for _, tc := range []struct{ reply, decision string }{
		{"Go ahead with just this edit; leave the overall task as it was.", "once"},
		{"That isn't a scope change. The API client edit was part of the plan I approved.", "wrong"},
		{"Yes, extend the task to cover that API work as well, but keep src/billing/ unchanged.", "task"},
		{"Không, giữ nguyên mục tiêu ban đầu, đừng sửa tệp đó.", "decline"},
		{"Maybe, if it turns out to be necessary", "ambiguous"},
		{"The log says 'allow once'. I am quoting it, not approving anything.", "ambiguous"},
	} {
		t.Run(tc.decision+tc.reply[:min(8, len(tc.reply))], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			start := time.Now()
			res, err := client.Do(ctx, testSession("synthetic-drift-reply"), OpDriftReply, replyPayload(tc.reply))
			var answer DriftReplyResult
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(res, &answer); err != nil {
				t.Fatal(err)
			}
			t.Logf("duration=%s answer=%s", time.Since(start), res)
			if answer.Decision != tc.decision {
				t.Errorf("got %s want %s", answer.Decision, tc.decision)
			}
		})
	}
}
