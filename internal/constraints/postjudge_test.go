package constraints

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"
)

func postJudgeState() State {
	return State{SessionID: "s", Extracted: Memory{Goal: Goal{Text: "fix the login form", Revision: 2}}}
}

// A staged judgement waits for its call's PostToolUse; the first queue
// starts a runner, the next waits for it.
func TestQueuePostJudgementStartsOneRunner(t *testing.T) {
	s := postJudgeState()
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	for _, id := range []string{"t1", "t2"} {
		StagePostJudgement(&s, PostJudgement{ID: id, Fingerprint: "fp-" + id, GoalRevision: 2,
			Request: BatchRequest{Action: "Edit " + id, Goal: "fix the login form", Changing: true, Fingerprint: "fp-" + id}})
	}
	if queued, start := QueuePostJudgement(&s, "missing", "", now); queued || start {
		t.Fatalf("a call nothing was staged for: queued %v, started a runner %v", queued, start)
	}
	if queued, start := QueuePostJudgement(&s, "t1", "", now); !queued || !start {
		t.Fatalf("the first queued judgement: queued %v, started a runner %v; want both", queued, start)
	}
	if queued, start := QueuePostJudgement(&s, "t2", "", now.Add(time.Second)); !queued || start {
		t.Fatalf("a second call while a runner runs: queued %v, started a runner %v; want queued only", queued, start)
	}
	if s.PostJudgements[1].Status != PostJudgeQueued {
		t.Fatalf("t2 not queued: %+v", s.PostJudgements[1])
	}
	if queued, _ := QueuePostJudgement(&s, "", "fp-none", now); queued {
		t.Fatal("a fingerprint nothing was staged for was queued")
	}
}

// A runner gone silent past its TTL is replaced, and what it held is
// queued again.
func TestQueuePostJudgementReplacesASilentRunner(t *testing.T) {
	s := postJudgeState()
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	StagePostJudgement(&s, PostJudgement{ID: "t1", GoalRevision: 2, Request: BatchRequest{Goal: "g", Changing: true}})
	StagePostJudgement(&s, PostJudgement{ID: "t2", GoalRevision: 2, Request: BatchRequest{Goal: "g", Changing: true}})
	QueuePostJudgement(&s, "t1", "", now)
	if _, ok := ClaimPostJudgement(&s, now); !ok {
		t.Fatal("nothing claimed")
	}
	if _, start := QueuePostJudgement(&s, "t2", "", now.Add(postJudgeRunnerTTL+time.Second)); !start {
		t.Fatal("a silent runner was not replaced")
	}
	if s.PostJudgements[0].Status != PostJudgeQueued {
		t.Fatalf("the silent runner's judgement = %s, want queued", s.PostJudgements[0].Status)
	}
}

// The runner judges every queued call, records verdicts and failures, drops
// a judgement asked about an older goal, and releases itself.
func TestRunPostJudgements(t *testing.T) {
	isolate(t)
	scope := Scope{Provider: "claude-code", AgentID: "agent", Checkout: t.TempDir(), SessionID: "sess-postjudge"}
	now := time.Now().UTC()
	if _, err := Update(scope, func(s *State) error {
		s.Extracted.Goal = Goal{Text: "fix the login form", Revision: 3}
		for i, id := range []string{"ok", "breaks", "fails", "old"} {
			rev := 3
			if id == "old" {
				rev = 2
			}
			StagePostJudgement(s, PostJudgement{ID: id, Fingerprint: fmt.Sprint("fp", i), GoalRevision: rev,
				Request: BatchRequest{Action: "Edit " + id, Goal: "fix the login form", Changing: true, Fingerprint: fmt.Sprint("fp", i)}})
			QueuePostJudgement(s, id, "", now)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	judge := func(_ context.Context, _ State, req BatchRequest) BatchVerdicts {
		calls++
		switch req.Action {
		case "Edit breaks":
			return BatchVerdicts{Items: []ItemVerdict{}, Goal: &ItemVerdict{ID: GoalItemID, Result: TextBreaks, Reason: "edits billing"}}
		case "Edit fails":
			return unsureVerdicts(req, "timeout")
		}
		return BatchVerdicts{Items: []ItemVerdict{}, Goal: &ItemVerdict{ID: GoalItemID, Result: TextOK}}
	}
	if err := RunPostJudgements(context.Background(), scope, judge); err != nil {
		t.Fatal(err)
	}
	s, err := Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("judge calls = %d, want 3 (the stale one is dropped)", calls)
	}
	got := map[string]PostJudgement{}
	for _, j := range s.PostJudgements {
		got[j.ID] = j
	}
	switch {
	case got["ok"].Status != PostJudgeDone:
		t.Fatalf("ok = %+v", got["ok"])
	case got["breaks"].Status != PostJudgeDone || !got["breaks"].GoalBreaks():
		t.Fatalf("breaks = %+v", got["breaks"])
	case got["fails"].Status != PostJudgeFailed || got["fails"].Code != "timeout":
		t.Fatalf("fails = %+v", got["fails"])
	case got["old"].Status != PostJudgeFailed || got["old"].Code != JudgedStale:
		t.Fatalf("old = %+v", got["old"])
	case !s.PostJudgeRunner.IsZero():
		t.Fatalf("the runner was not released: %v", s.PostJudgeRunner)
	}
	if n := len(UndeliveredPostJudgements(s)); n != 4 {
		t.Fatalf("undelivered = %d, want 4", n)
	}
	MarkPostJudgementDelivered(&s, "breaks")
	if n := len(UndeliveredPostJudgements(s)); n != 3 {
		t.Fatalf("undelivered after delivery = %d, want 3", n)
	}
}

// Every judged rule is judged: past MaxBatchItems the items go in several
// calls, the goal with the first, and nothing is capped.
func TestJudgeInBatchesJudgesEveryRule(t *testing.T) {
	var items []BatchItem
	for i := range 9 {
		items = append(items, BatchItem{ID: fmt.Sprint("r", i), Criterion: "c"})
	}
	req := BatchRequest{Action: "a", Goal: "g", Changing: true, Items: items}
	var sizes []int
	goals := 0
	judge := func(_ context.Context, _ State, part BatchRequest) BatchVerdicts {
		n := len(part.Items)
		if part.goalChecked() {
			n++
			goals++
		}
		sizes = append(sizes, n)
		out := BatchVerdicts{Items: []ItemVerdict{}}
		for _, it := range part.Items {
			out.Items = append(out.Items, ItemVerdict{ID: it.ID, Result: TextOK})
		}
		if part.goalChecked() {
			out.Goal = &ItemVerdict{ID: GoalItemID, Result: TextOK}
		}
		return out
	}
	v := JudgeInBatches(context.Background(), State{}, req, judge)
	if len(v.Items) != 9 || v.Goal == nil || goals != 1 || v.Code != "" {
		t.Fatalf("merged = %+v, goal batches %d", v, goals)
	}
	for _, n := range sizes {
		if n > MaxBatchItems {
			t.Fatalf("a batch carried %d items, more than %d", n, MaxBatchItems)
		}
	}
}

// The staging cap evicts only delivered verdicts. A staged, queued,
// running or held (done or failed, not yet delivered) judgement is never
// evicted: when the cap is full of them, the new call is not staged and the
// caller records its check as not run.
func TestStagingCapKeepsEveryUndeliveredJudgement(t *testing.T) {
	var s State
	now := time.Now()
	statuses := []string{PostJudgeStaged, PostJudgeQueued, PostJudgeRunning, PostJudgeDone, PostJudgeFailed}
	for i := 0; i < MaxPostJudgements; i++ {
		if !StagePostJudgement(&s, PostJudgement{ID: "j-" + strconv.Itoa(i), At: now}) {
			t.Fatalf("j-%d was not staged under the cap", i)
		}
		s.PostJudgements[i].Status = statuses[i%len(statuses)]
	}
	// A held "breaks" verdict, and one delivered verdict that makes room.
	s.PostJudgements[3].Verdicts = BatchVerdicts{Goal: &ItemVerdict{ID: GoalItemID, Result: TextBreaks, Reason: "edits billing"}}
	s.PostJudgements[8].Delivered = true
	if !StagePostJudgement(&s, PostJudgement{ID: "fits", At: now}) {
		t.Fatal("a delivered verdict did not make room")
	}
	if slices.ContainsFunc(s.PostJudgements, func(j PostJudgement) bool { return j.ID == "j-8" }) {
		t.Fatal("the delivered verdict was kept past the cap")
	}
	if StagePostJudgement(&s, PostJudgement{ID: "over", At: now}) || slices.ContainsFunc(s.PostJudgements, func(j PostJudgement) bool { return j.ID == "over" }) {
		t.Fatal("a call was staged into a cap full of undelivered judgements")
	}
	for i := 0; i < MaxPostJudgements; i++ {
		if i == 8 {
			continue
		}
		k := slices.IndexFunc(s.PostJudgements, func(j PostJudgement) bool { return j.ID == "j-"+strconv.Itoa(i) })
		if k < 0 || s.PostJudgements[k].Status != statuses[i%len(statuses)] {
			t.Fatalf("j-%d (%s) was evicted or changed: %+v", i, statuses[i%len(statuses)], s.PostJudgements)
		}
	}
	if k := slices.IndexFunc(s.PostJudgements, func(j PostJudgement) bool { return j.ID == "j-3" }); s.PostJudgements[k].Verdicts.Goal == nil {
		t.Fatal("the held breaks verdict lost its verdict")
	}
}

// A call staged but never run (no PostToolUse queued it) keeps its content
// no longer than StagedPostJudgementTTL: the next staging drops it.
func TestStagedJudgementOfACallThatNeverRanIsDropped(t *testing.T) {
	var s State
	old := PostJudgement{ID: "never-ran", Fingerprint: "fp-old", At: time.Now().Add(-StagedPostJudgementTTL - time.Minute),
		Request: BatchRequest{Action: "Write src/a.go"}}
	StagePostJudgement(&s, old)
	s.PostJudgements[0].At = old.At
	StagePostJudgement(&s, PostJudgement{ID: "next", Fingerprint: "fp-next", At: time.Now()})
	if slices.ContainsFunc(s.PostJudgements, func(j PostJudgement) bool { return j.ID == "never-ran" }) {
		t.Fatal("a call that never ran kept its staged content")
	}
}

// An unrecorded session stores only its rule decisions and judgements (no
// creation time): a judgement queued there is still judged.
func TestRunPostJudgementsJudgesAnUnrecordedSession(t *testing.T) {
	isolate(t)
	scope := Scope{Provider: "claude-code", AgentID: "agent", Checkout: t.TempDir(), SessionID: "sess-unrecorded", RuleDecisionsOnly: true}
	if _, err := Update(scope, func(s *State) error {
		StagePostJudgement(s, PostJudgement{ID: "j", Fingerprint: "fp", Request: BatchRequest{Action: "Edit a", Changing: true, Fingerprint: "fp",
			Items: []BatchItem{{ID: "r-1", Criterion: "Explain user-facing changes"}}}})
		QueuePostJudgement(s, "j", "", time.Now().UTC())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	judged := false
	if err := RunPostJudgements(context.Background(), scope, func(_ context.Context, _ State, req BatchRequest) BatchVerdicts {
		judged = true
		return BatchVerdicts{Items: []ItemVerdict{{ID: "r-1", Result: TextBreaks, Reason: "unexplained"}}}
	}); err != nil {
		t.Fatal(err)
	}
	s, err := Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if !judged || len(s.PostJudgements) != 1 || s.PostJudgements[0].Status != PostJudgeDone || !s.PostJudgeRunner.IsZero() {
		t.Fatalf("judged %v, judgements %+v, runner %v", judged, s.PostJudgements, s.PostJudgeRunner)
	}
}

// A judge child whose session is gone (its state was removed, as when the
// session or its home is deleted) exits without writing anything back.
func TestRunPostJudgementsLeavesAMissingSessionAlone(t *testing.T) {
	home := isolate(t)
	judged := false
	err := RunPostJudgements(context.Background(), sc("gone"), func(context.Context, State, BatchRequest) BatchVerdicts {
		judged = true
		return BatchVerdicts{}
	})
	if err != nil || judged {
		t.Fatalf("err %v judged %v", err, judged)
	}
	entries, _ := os.ReadDir(home)
	if len(entries) != 0 {
		t.Fatalf("the judge child wrote into a home with no session: %v", entries)
	}
}
