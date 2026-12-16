package hookflow

import (
	"context"
	"fmt"
	"io"
	"log"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// When the staging cap is full of judgements still on their way (queued,
// running or held for delivery), none of them is dropped: the new call is
// not staged, and its check is recorded as not run (queue_full).
func TestGoalCoverageNotesACallTheFullQueueCannotTake(t *testing.T) {
	f := newPerCall(t)
	setGoal(t, f)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir, Proc: "hook"}))
	if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
		for i := range constraints.MaxPostJudgements {
			constraints.StagePostJudgement(s, constraints.PostJudgement{ID: fmt.Sprint("q", i), GoalRevision: s.EffectiveGoal().Revision, At: time.Now()})
			s.PostJudgements[i].Status = constraints.PostJudgeQueued
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	res := PerCallGate(context.Background(), io.Discard, log.New(io.Discard, "", 0), PerCallInput{Contract: denyContract{}, Scope: f.scope,
		Cwd: f.root, Tool: "Write", Input: f.edit(t, "src/new.ts", "x"), ToolUseID: "new"})
	if res.staged != "" {
		t.Fatalf("the new call was staged into a full queue: %q", res.staged)
	}
	s, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.PostJudgements) != constraints.MaxPostJudgements {
		t.Fatalf("judgements = %d, want the %d queued ones kept", len(s.PostJudgements), constraints.MaxPostJudgements)
	}
	for _, j := range s.PostJudgements {
		if j.Status != constraints.PostJudgeQueued {
			t.Fatalf("a queued judgement changed: %+v", j)
		}
	}
	records, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	notes := 0
	for _, rec := range records {
		if o, ok := constraints.CheckOccurrenceOf(rec); ok && o.Check == "goal_coverage" && o.Rule == constraints.JudgedQueueFull {
			notes++
		}
	}
	if notes != 1 {
		t.Fatalf("queue_full notes = %d, want 1 for the new call", notes)
	}
}

// A post-call judgement that timed out is recorded as goal coverage, once,
// with its code, as a silent record: nobody is told.
func TestGoalCoverageRecordsAFailedJudgement(t *testing.T) {
	for _, provider := range []string{"codex", "claude-code"} {
		t.Run(provider, func(t *testing.T) {
			f := newPerCall(t)
			f.scope.Provider = provider
			setGoal(t, f)
			dir := t.TempDir()
			t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir, Proc: "hook"}))
			t.Cleanup(SetPerCallJudge(func(_ context.Context, _ *lms.Client, _ constraints.State, req constraints.BatchRequest) constraints.BatchVerdicts {
				return constraints.BatchVerdicts{Items: []constraints.ItemVerdict{}, Code: lms.CodeTimeout,
					Goal: &constraints.ItemVerdict{ID: constraints.GoalItemID, Result: constraints.TextUnsure}}
			}))
			logger := log.New(io.Discard, "", 0)
			for i := range 3 {
				in := PerCallInput{Contract: denyContract{}, Scope: f.scope, Cwd: f.root, Tool: "Write",
					Input: f.edit(t, fmt.Sprintf("src/f%d.ts", i), "x"), ToolUseID: fmt.Sprint("t", i)}
				res := PerCallGate(context.Background(), io.Discard, logger, in)
				if res.Handled || res.Notification != "" {
					t.Fatalf("call %d: a failed judgement interrupted: %+v", i, res)
				}
				queuePostJudgement(logger, f.scope, in.Cwd, "Write", in.Input, in.ToolUseID)
			}
			records, _, err := trace.Read(dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			timeouts := 0
			for _, rec := range records {
				o, ok := constraints.CheckOccurrenceOf(rec)
				if !ok || o.Check != "goal_coverage" {
					continue
				}
				if o.Provider != provider || o.SessionID != f.scope.SessionID || o.SessionRef != "sref1_"+f.scope.Key() || o.RuleVersion == "" ||
					o.Coverage != "unavailable" || o.Stage != "post_tool" {
					t.Fatalf("invalid goal coverage evidence: %+v", o)
				}
				if o.Rule == lms.CodeTimeout {
					timeouts++
				}
			}
			// Two of the three judgements were delivered (the third waits
			// for the next call): each is recorded once.
			if timeouts != 2 {
				t.Fatalf("timeouts recorded = %d, want 2", timeouts)
			}
		})
	}
}
