package hookflow

import (
	"bytes"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestExplicitDriftBatchWithoutInference(t *testing.T) {
	root, scope := fileBudgetSession(t, "batch-no-model", devconfig.LocalActionBlock)
	paths := []string{"src/api/a.ts", "src/billing/b.ts", "src/data/c.ts", "src/other/d.ts"}
	for _, path := range paths {
		untilAsked(t, scope, root, path)
	}
	before, _ := constraints.Load(scope)
	questions := constraints.PendingDriftQuestions(before)
	ids := []string{questions[0].ID, questions[1].ID, questions[2].ID}
	prompt := "Allow once for " + strings.Join(ids, ", ") + "."
	run := func() string {
		var out bytes.Buffer
		resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "batch-turn", prompt, true, nil)
		return out.String()
	}
	run()
	after, _ := constraints.Load(scope)
	if len(after.Drift.Receipts) != 3 || len(constraints.PendingDriftQuestions(after)) != 1 {
		t.Fatalf("batch not recorded: receipts=%d pending=%d", len(after.Drift.Receipts), len(constraints.PendingDriftQuestions(after)))
	}
	if out := run(); !strings.Contains(out, "already recorded") {
		t.Fatalf("batch replay was not idempotent: %s", out)
	}
	for i, path := range paths[:3] {
		if r, out := driftWrite(t, scope, root, path, "retry-"+ids[i]); r.Handled {
			t.Fatalf("approved retry blocked: %s", out)
		} else {
			refuseBudgetFixtureWrite(r)
		}
		// Each answer holds for its exact call for the rest of the session;
		// one changed argument is asked again.
		if r, out := driftWrite(t, scope, root, path, "later-"+ids[i]); r.Handled {
			t.Fatalf("the identical call was asked again: %s", out)
		} else {
			refuseBudgetFixtureWrite(r)
		}
		if r, out := driftWriteContent(t, scope, root, path, "changed", "changed-"+ids[i]); !r.Handled {
			t.Fatalf("a changed call reused the answer: %s", out)
		}
	}
	if r, _ := driftWrite(t, scope, root, paths[3], "unrelated-retry"); !r.Handled {
		t.Fatal("batch approved unrelated review")
	}
}

func TestInvalidDriftBatchDoesNotPartiallyApprove(t *testing.T) {
	for _, suffix := range []string{"D-0000000000000000", "not-a-review", "allow everything"} {
		t.Run(suffix, func(t *testing.T) {
			root, scope := fileBudgetSession(t, "invalid-batch", devconfig.LocalActionBlock)
			untilAsked(t, scope, root, "src/api/a.ts")
			before, _ := constraints.Load(scope)
			id := constraints.PendingDriftQuestions(before)[0].ID
			var out bytes.Buffer
			resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "bad-turn", "Allow once for "+id+", "+suffix, true, nil)
			after, _ := constraints.Load(scope)
			if len(after.Drift.Receipts) != 0 || len(constraints.PendingDriftQuestions(after)) != 1 {
				t.Fatalf("invalid batch changed approvals: %s", &out)
			}
		})
	}
}

func TestCompletedDriftBatchReplayNeedsNoOpenQuestion(t *testing.T) {
	root, scope := fileBudgetSession(t, "completed-batch", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/a.ts")
	untilAsked(t, scope, root, "src/billing/b.ts")
	s, _ := constraints.Load(scope)
	q := constraints.PendingDriftQuestions(s)
	prompt := "Allow once for " + q[0].ID + " and " + q[1].ID
	for i := range 2 {
		var out bytes.Buffer
		if !resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "batch-event", prompt, true, nil) {
			t.Fatal("completed batch lost its replay receipt")
		}
		if i == 1 && (!strings.Contains(out.String(), "already recorded") || dialogReviewID.MatchString(out.String())) {
			t.Fatal("replay must acknowledge the existing decision without exposing internal IDs")
		}
	}
	s, _ = constraints.Load(scope)
	if len(s.Drift.Receipts) != 2 || len(constraints.PendingDriftQuestions(s)) != 0 {
		t.Fatal("replay changed approvals")
	}
}

func TestConflictingBatchRollsBackEarlierNewDecision(t *testing.T) {
	root, scope := fileBudgetSession(t, "conflict-rollback", devconfig.LocalActionBlock)
	untilAsked(t, scope, root, "src/api/a.ts")
	untilAsked(t, scope, root, "src/billing/b.ts")
	s, _ := constraints.Load(scope)
	q := constraints.PendingDriftQuestions(s)
	base := constraints.DriftReply{SessionID: scope.SessionID, GoalRevision: s.EffectiveGoal().Revision, ExplicitID: true, Form: constraints.DriftAckDecline, QuestionID: q[1].ID, EventID: "declined"}
	if _, err := applyDriftReplies(t.Context(), scope, []constraints.DriftReply{base}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "conflict", "Allow once for "+q[0].ID+", "+q[1].ID, true, nil)
	s, _ = constraints.Load(scope)
	if len(s.Drift.Receipts) != 1 || len(constraints.PendingDriftQuestions(s)) != 1 || constraints.HasDriftOnce(s, q[0].Result.ActionKey) {
		t.Fatal("batch left a partial approval")
	}
}

func TestPlanCorrectionWithoutInference(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	for _, prompt := range []string{"That work is already part of the plan", "This is already part of the plan."} {
		root, scope := fileBudgetSession(t, "correction-no-model", devconfig.LocalActionBlock)
		untilAsked(t, scope, root, "src/api/a.ts")
		var out bytes.Buffer
		resolveNaturalDrift(t.Context(), &out, log.New(io.Discard, "", 0), scope, "correction-turn", prompt, true, nil)
		after, _ := constraints.Load(scope)
		if len(after.Drift.Receipts) != 1 || after.Drift.Receipts[0].Form != constraints.DriftAckWrong {
			t.Fatalf("clear correction depended on inference: %s", &out)
		}
	}
}
