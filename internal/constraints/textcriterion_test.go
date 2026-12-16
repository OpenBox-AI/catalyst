package constraints

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestTextCriterionPutsTheCriterionVerbatim(t *testing.T) {
	var got lms.JudgePayload
	cl, n := judgeHelper(t, func(req lms.Request) lms.Response {
		_ = json.Unmarshal(req.Payload, &got)
		r, _ := json.Marshal(lms.JudgeResult{Verdict: "FAIL", Reason: "The new handler validates nothing."})
		return lms.Response{OK: true, Result: r}
	})
	crit := "New API endpoints need input validation"
	v := JudgeTextCriterion(context.Background(), cl, textState(), crit, "Edit src/api/users.ts\n+ app.post('/users', h)")
	if n.Load() != 1 || got.Family != lms.FamilyTextCriterion || got.RuleText != crit || len(got.Candidates) != 0 ||
		!strings.Contains(got.Hunk, "app.post") {
		t.Fatalf("payload = %+v (calls %d)", got, n.Load())
	}
	if v.Result != TextBreaks || v.Reason != "The new handler validates nothing." {
		t.Fatalf("verdict = %+v", v)
	}
}

func TestTextCriterionOutcomes(t *testing.T) {
	cases := []struct {
		answer func(lms.Request) lms.Response
		want   string
	}{
		{verdict("PASS"), TextOK},
		{verdict("UNSURE"), TextUnsure},
		{verdict("MAYBE"), TextUnsure},
		{helperError(lms.CodeTimeout), TextUnsure},
	}
	for _, tc := range cases {
		cl, _ := judgeHelper(t, tc.answer)
		if got := JudgeTextCriterion(context.Background(), cl, textState(), "c", "a"); got.Result != tc.want {
			t.Errorf("result = %+v, want %s", got, tc.want)
		}
	}
	if got := JudgeTextCriterion(context.Background(), nil, State{}, "c", "a"); got.Result != TextUnsure || got.Code != JudgedNoHelper {
		t.Fatalf("no helper = %+v", got)
	}
}

func TestTextCriterionPayloadOmitsFamilyForReuse(t *testing.T) {
	b, err := json.Marshal(lms.JudgePayload{RuleText: "r", Hunk: "h"})
	if err != nil || strings.Contains(string(b), "family") {
		t.Fatalf("a reuse payload must stay byte-identical: %s %v", b, err)
	}
}

func textState() State {
	return State{SessionID: "text-sess", Tool: testTool, AgentID: testAgent, ProjectRoot: "/tmp/project"}
}
