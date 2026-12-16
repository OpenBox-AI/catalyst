package constraints

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestApplicableFiltersByKindScopeAndPaths(t *testing.T) {
	rules := []ActiveRule{
		{UID: "backend", Method: MethodExact, Kinds: []string{"change"}, Paths: []string{"example-backend/**"}},
		{UID: "npm", Method: MethodExact, Kinds: []string{"command"}, Paths: []string{"**"}},
		{UID: "api", Method: MethodJudged, Scope: []string{"src/api/**"}},
		{UID: "anywhere", Method: MethodJudged},
		{UID: "later", Method: MethodUncompiled, Scope: []string{"src/**"}},
		{UID: "scoped-out", Method: MethodExact, Kinds: []string{"change"}, Scope: []string{"docs/**"}},
	}
	ids := func(rs []ActiveRule) string {
		var out []string
		for _, r := range rs {
			out = append(out, r.UID)
		}
		return strings.Join(out, ",")
	}
	cases := []struct {
		call             CallShape
		apply, uncompile string
	}{
		{CallShape{Kind: "change", Paths: []string{"example-backend/a.ts"}}, "backend,anywhere", ""},
		{CallShape{Kind: "change", Paths: []string{"src/api/users.ts"}}, "api,anywhere", "later"},
		{CallShape{Kind: "command"}, "npm,anywhere", ""},
		{CallShape{Kind: "change", UnknownPath: true}, "backend,api,anywhere,scoped-out", "later"},
		{CallShape{Kind: "read", Paths: []string{"src/api/a.ts"}}, "api,anywhere", "later"},
		{CallShape{Kind: "change", Paths: []string{"web/a.tsx"}}, "anywhere", ""},
	}
	for _, tc := range cases {
		apply, unc := Applicable(rules, tc.call)
		if ids(apply) != tc.apply || ids(unc) != tc.uncompile {
			t.Errorf("Applicable(%+v) = %s / %s, want %s / %s", tc.call, ids(apply), ids(unc), tc.apply, tc.uncompile)
		}
	}
}

func batchHelper(t *testing.T, answer func(lms.JudgePayload) lms.JudgeResult) (*lms.Client, *int) {
	t.Helper()
	n := new(int)
	cl, _ := judgeHelper(t, func(req lms.Request) lms.Response {
		*n++
		var p lms.JudgePayload
		_ = json.Unmarshal(req.Payload, &p)
		r, _ := json.Marshal(answer(p))
		return lms.Response{OK: true, Result: r}
	})
	return cl, n
}

func TestBatchOneCallForAllItems(t *testing.T) {
	var got lms.JudgePayload
	cl, n := batchHelper(t, func(p lms.JudgePayload) lms.JudgeResult {
		got = p
		return lms.JudgeResult{Verdict: "FAIL", Items: []lms.JudgeItemResult{
			{ID: "1", Verdict: "FAIL", Reason: "No validation on the new route."},
			{ID: "2", Verdict: "PASS", Reason: "Fine."},
			{ID: "goal", Verdict: "UNSURE"},
		}}
	})
	v := JudgeBatch(context.Background(), cl, textState(), BatchRequest{
		Action: "Edit src/api/users.ts\n+ app.post('/users', h)", Changing: true,
		Items: []BatchItem{{ID: "1", Criterion: "New API endpoints need input validation"}, {ID: "2", Criterion: "Use UTC"}},
		Goal:  "Add a users endpoint",
	})
	if *n != 1 || got.Family != lms.FamilyBatch || len(got.Items) != 3 || got.Items[2].ID != GoalItemID ||
		!strings.Contains(got.Items[2].Criterion, "Add a users endpoint") {
		t.Fatalf("payload = %+v (calls %d)", got, *n)
	}
	if len(v.Items) != 2 || v.Items[0].Result != TextBreaks || v.Items[1].Result != TextOK || v.Goal == nil || v.Goal.Result != TextUnsure {
		t.Fatalf("verdicts = %+v", v)
	}
}

func TestBatchSkipsTheModelWhenNothingIsJudged(t *testing.T) {
	cl, n := batchHelper(t, func(lms.JudgePayload) lms.JudgeResult { return lms.JudgeResult{Verdict: "PASS"} })
	v := JudgeBatch(context.Background(), cl, textState(), BatchRequest{Action: "Edit a", Changing: true})
	if *n != 0 || len(v.Items) != 0 || v.Goal != nil {
		t.Fatalf("no items and no goal must skip the model: %+v (calls %d)", v, *n)
	}
	// The goal is checked only on changing calls.
	v = JudgeBatch(context.Background(), cl, textState(), BatchRequest{Action: "Read a", Goal: "g"})
	if *n != 0 || v.Goal != nil {
		t.Fatalf("a read never runs the goal check: %+v", v)
	}
}

func TestBatchTimeoutAndMissingItemsAreUnsure(t *testing.T) {
	cl, _ := batchHelper(t, func(lms.JudgePayload) lms.JudgeResult {
		return lms.JudgeResult{Verdict: "PASS", Items: []lms.JudgeItemResult{{ID: "1", Verdict: "PASS"}}}
	})
	v := JudgeBatch(context.Background(), cl, textState(), BatchRequest{Action: "a", Changing: true,
		Items: []BatchItem{{ID: "1", Criterion: "c1"}, {ID: "2", Criterion: "c2"}}})
	if v.Items[0].Result != TextOK || v.Items[1].Result != TextUnsure {
		t.Fatalf("a missing item is unsure: %+v", v)
	}
	v = JudgeBatch(context.Background(), nil, textState(), BatchRequest{Action: "a", Changing: true, Items: []BatchItem{{ID: "1", Criterion: "c"}}})
	if v.Items[0].Result != TextUnsure || v.Code != JudgedNoHelper {
		t.Fatalf("no helper = %+v", v)
	}
}

func TestVerdictCacheReusesAnswersForTheSameActionAndRules(t *testing.T) {
	var s State
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	req := BatchRequest{Action: "Edit a", Changing: true, Fingerprint: "fp", Items: []BatchItem{{ID: "r1", Criterion: "c1"}}}
	if _, ok := CachedVerdicts(s, req); ok {
		t.Fatal("empty cache hit")
	}
	v := BatchVerdicts{Items: []ItemVerdict{{ID: "r1", Result: TextBreaks, Reason: "x"}}}
	StoreVerdicts(&s, req, v, now)
	got, ok := CachedVerdicts(s, req)
	if !ok || got.Items[0].Result != TextBreaks {
		t.Fatalf("cache = %+v %v", got, ok)
	}
	other := req
	other.Items = []BatchItem{{ID: "r1", Criterion: "c1 changed"}}
	if _, ok := CachedVerdicts(s, other); ok {
		t.Fatal("a different constraint set must miss")
	}
	other = req
	other.Fingerprint = "fp2"
	if _, ok := CachedVerdicts(s, other); ok {
		t.Fatal("a different action must miss")
	}
	// An unsure (timeout) answer is not cached: the next call may get a verdict.
	StoreVerdicts(&s, other, BatchVerdicts{Items: []ItemVerdict{{ID: "r1", Result: TextUnsure}}, Code: lms.CodeTimeout}, now)
	if _, ok := CachedVerdicts(s, other); ok {
		t.Fatal("a timeout must not be cached")
	}
	for i := 0; i < MaxCachedVerdicts+5; i++ {
		r := req
		r.Fingerprint = string(rune('a'+i%26)) + strings.Repeat("x", i)
		StoreVerdicts(&s, r, v, now)
	}
	if len(s.Verdicts) != MaxCachedVerdicts {
		t.Fatalf("cache size = %d", len(s.Verdicts))
	}
}

// A judged check that declares applies_to kinds applies only to those kinds;
// one that declares none (compiled before judged rules declared kinds)
// applies to every kind, as before.
func TestApplicableHonoursAJudgedChecksKinds(t *testing.T) {
	rules := []ActiveRule{
		{UID: "changes-only", Method: MethodJudged, Kinds: []string{CallChange}},
		{UID: "every-kind", Method: MethodJudged},
	}
	for _, tc := range []struct{ kind, want string }{
		{CallRead, "every-kind"}, {CallCommand, "every-kind"}, {CallChange, "changes-only,every-kind"},
	} {
		apply, _ := Applicable(rules, CallShape{Kind: tc.kind})
		var got []string
		for _, r := range apply {
			got = append(got, r.UID)
		}
		if strings.Join(got, ",") != tc.want {
			t.Errorf("Applicable(%s) = %v, want %s", tc.kind, got, tc.want)
		}
	}
}

// A judge that sleeps past its context's deadline is a timeout code, every
// item and the goal unsure.
func TestJudgeBatchPastTheDeadlineIsATimeout(t *testing.T) {
	cl := &lms.Client{Respond: func(ctx context.Context, _ lms.Request) (lms.Result, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	req := BatchRequest{Action: "a", Changing: true, Goal: "g", Items: []BatchItem{{ID: "1", Criterion: "c"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	v := JudgeBatch(ctx, cl, textState(), req)
	if v.Code != lms.CodeTimeout || v.Goal == nil || v.Goal.Result != TextUnsure || v.Items[0].Result != TextUnsure {
		t.Fatalf("a judge past its deadline = %+v", v)
	}
}
