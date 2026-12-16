package constraints

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// openReceiptQuestion opens one drift question naming two paths.
func openReceiptQuestion(t *testing.T, s *State, key string, now time.Time) DriftPending {
	t.Helper()
	r := DecideDrift(*s, nil, DriftConfig{}, key, Attempt{})
	r.Active, r.Unavailable = true, true
	r.Signals = []DriftSignal{{Kind: SignalOutsideArea, Path: "billing/" + key + ".go"}, {Kind: SignalOutsideArea, Path: "billing/shared.go"}}
	p := CommitDrift(s, r, true, "Include billing for "+key+"?", now)
	if p == nil {
		t.Fatalf("no question for %s", key)
	}
	return *p
}

func receiptFor(s State, id string) (DriftReceipt, int) {
	var found DriftReceipt
	n := 0
	for _, r := range s.Drift.Receipts {
		if r.QuestionID == id {
			found, n = r, n+1
		}
	}
	return found, n
}

// An answered question keeps its text, paths and when it was asked, so a
// resolved decision can still be shown.
func TestDriftReceiptKeepsTheQuestion(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	s := State{SessionID: "receipt-text"}
	SetGoal(&s, "Edit the login page")
	asked := time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC)
	p := openReceiptQuestion(t, &s, "invoice", asked)
	out := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
		GoalRevision: p.Result.GoalRevision, Form: DriftAckWrong})
	if out.Status != DriftApplied {
		t.Fatalf("wrong failed: %+v", out)
	}
	got, n := receiptFor(s, p.ID)
	if n != 1 || got.Form != DriftAckWrong || got.Question != p.Question || !got.AskedAt.Equal(asked) ||
		len(got.Paths) != 2 || got.Paths[0] != "billing/invoice.go" || got.Closed() {
		t.Fatalf("receipt = %+v", got)
	}
}

// A question dropped unanswered leaves a closing receipt saying why: the
// goal changed (replace, refine, or a preserve that moved the revision),
// the goal completed, or drift stopped asking.
func TestDriftQuestionsClosedUnansweredKeepAReceipt(t *testing.T) {
	asked := time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		close func(*State)
		form  string
	}{
		{"goal replaced", func(s *State) { SetGoal(s, "Switch to the billing page") }, DriftClosedGoalChanged},
		{"goal refined", func(s *State) {
			prev := s.EffectiveGoal().Revision
			s.Extracted.Goal.Revision = s.MemoryRevision() + 1
			OnGoalOp(s, lms.GoalRefine, prev)
		}, DriftClosedGoalChanged},
		{"revision moved by rules alone", func(s *State) {
			prev := s.EffectiveGoal().Revision
			s.Extracted.Goal.Revision = s.MemoryRevision() + 1
			OnGoalOp(s, lms.GoalPreserve, prev)
		}, DriftClosedGoalChanged},
		{"goal complete", func(s *State) {
			prev := s.EffectiveGoal().Revision
			s.Extracted.Goal.Status = GoalComplete
			OnGoalOp(s, lms.GoalComplete, prev)
		}, DriftClosedGoalComplete},
		{"drift stopped asking", ClearDriftQuestions, DriftClosedModeChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := State{SessionID: "receipt-close"}
			SetGoal(&s, "Edit the login page")
			p := openReceiptQuestion(t, &s, "invoice", asked)
			tc.close(&s)
			if len(PendingDriftQuestions(s)) != 0 || len(s.Drift.PendingQuestions) != 0 {
				t.Fatalf("question still stored: %+v", s.Drift.PendingQuestions)
			}
			got, n := receiptFor(s, p.ID)
			if n != 1 || got.Form != tc.form || !got.Closed() || got.Question != p.Question || len(got.Paths) != 2 ||
				got.GoalRevision != p.Result.GoalRevision || got.At.IsZero() {
				t.Fatalf("closing receipt = %+v (count %d)", got, n)
			}
			if s.Drift.ReceiptsRetired {
				t.Fatal("a closing receipt marked the replay guard retired")
			}
			// A reply to the closed question is stale, never a conflict with
			// an answer, and never an approval.
			out := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
				GoalRevision: p.Result.GoalRevision, Form: DriftAckOnce})
			if out.Status == DriftApplied || out.Status == DriftConflicting || out.Status == DriftAlreadyApplied {
				t.Fatalf("reply to a closed question: %+v", out)
			}
		})
	}
}

// A task answer moves the goal itself: its own question keeps one task
// receipt, and only the other open question is closed by the change.
func TestDriftTaskAnswerIsNotAlsoClosed(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	s := State{SessionID: "receipt-task"}
	SetGoal(&s, "Edit the login page")
	now := time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC)
	answered := openReceiptQuestion(t, &s, "invoice", now)
	other := openReceiptQuestion(t, &s, "ledger", now.Add(time.Second))
	out := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: answered.ID, ExplicitID: true,
		GoalRevision: answered.Result.GoalRevision, Form: DriftAckTask, Reason: "billing work is part of this task"})
	if out.Status != DriftApplied {
		t.Fatalf("task failed: %+v", out)
	}
	if got, n := receiptFor(s, answered.ID); n != 1 || got.Form != DriftAckTask {
		t.Fatalf("answered question receipts = %d, last %+v", n, got)
	}
	if got, n := receiptFor(s, other.ID); n != 1 || got.Form != DriftClosedGoalChanged {
		t.Fatalf("other question receipts = %d, last %+v", n, got)
	}
}

// Closing receipts share the existing cap, and retiring them alone never
// opens a gap in the replay guard or the approval history.
func TestDriftClosingReceiptsKeepTheCap(t *testing.T) {
	s := State{SessionID: "receipt-cap"}
	SetGoal(&s, "Edit the login page")
	now := time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC)
	for i := range maxDriftReceipts + 4 {
		openReceiptQuestion(t, &s, "edit-"+string(rune('a'+i%26))+string(rune('a'+i/26)), now.Add(time.Duration(i)*time.Second))
		ClearDriftQuestions(&s)
	}
	if len(s.Drift.Receipts) != maxDriftReceipts || s.Drift.ReceiptsRetired || !s.Drift.ReceiptHistoryGapAt.IsZero() {
		t.Fatalf("receipts %d, retired %v, gap %v", len(s.Drift.Receipts), s.Drift.ReceiptsRetired, s.Drift.ReceiptHistoryGapAt)
	}
}

func trimReceipt(id, form string, at time.Time, question string) DriftReceipt {
	return DriftReceipt{QuestionID: id, GoalRevision: 1, ActionKey: "key-" + id, Form: form, Fingerprint: id, At: at, Question: question}
}

// receiptIDs lists the kept receipts' question ids in order, split into
// answers and closing receipts.
func receiptIDs(d Drift) (answers, closing []string) {
	for _, r := range d.Receipts {
		if r.Closed() {
			closing = append(closing, r.QuestionID)
		} else {
			answers = append(answers, r.QuestionID)
		}
	}
	return answers, closing
}

// Closing receipts over the count cap go before any answer, oldest first,
// even when they are newer than the answers they sit beside, and no gap
// opens in the replay guard.
func TestDriftCountTrimDropsClosingReceiptsFirst(t *testing.T) {
	now := time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC)
	var d Drift
	var wantAnswers, wantClosing []string
	closingSeen := 0
	for i := range maxDriftReceipts + 8 {
		at := now.Add(time.Duration(i) * time.Second)
		id := fmt.Sprintf("D-%016d", i)
		if i%4 == 0 {
			d.Receipts = append(d.Receipts, trimReceipt(id, DriftAckOnce, at, ""))
			wantAnswers = append(wantAnswers, id)
			continue
		}
		d.Receipts = append(d.Receipts, trimReceipt(id, DriftClosedGoalChanged, at, ""))
		if closingSeen++; closingSeen > 8 {
			wantClosing = append(wantClosing, id)
		}
	}
	boundDriftReplies(&d)
	answers, closing := receiptIDs(d)
	if len(d.Receipts) != maxDriftReceipts || !slices.Equal(answers, wantAnswers) || !slices.Equal(closing, wantClosing) {
		t.Fatalf("kept %d receipts\nanswers %v\nwant    %v\nclosing %v\nwant    %v", len(d.Receipts), answers, wantAnswers, closing, wantClosing)
	}
	if d.ReceiptsRetired || !d.ReceiptHistoryGapAt.IsZero() {
		t.Fatalf("retired %v, gap %v", d.ReceiptsRetired, d.ReceiptHistoryGapAt)
	}
}

// Over the byte budget, closing receipts go first too: before any answer and
// before a question still waiting, however old that question is.
func TestDriftByteTrimDropsClosingReceiptsFirst(t *testing.T) {
	now := time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC)
	big := strings.Repeat("q", 8<<10)
	d := Drift{PendingQuestions: []DriftPending{{ID: "D-WAITING00000000", Question: "Still waiting?", At: now.Add(-time.Hour)}}}
	var wantAnswers []string
	for i := range 24 {
		at := now.Add(time.Duration(i) * time.Second)
		id := fmt.Sprintf("D-%016d", i)
		if i%6 == 0 {
			d.Receipts = append(d.Receipts, trimReceipt(id, DriftAckWrong, at, "short"))
			wantAnswers = append(wantAnswers, id)
			continue
		}
		d.Receipts = append(d.Receipts, trimReceipt(id, DriftClosedGoalComplete, at, big))
	}
	if driftReplyBytes(d) <= maxDriftReplyData {
		t.Fatalf("fixture under budget: %d bytes", driftReplyBytes(d))
	}
	boundDriftReplies(&d)
	answers, closing := receiptIDs(d)
	if driftReplyBytes(d) > maxDriftReplyData || !slices.Equal(answers, wantAnswers) || len(closing) == 0 {
		t.Fatalf("bytes %d, answers %v want %v, closing %v", driftReplyBytes(d), answers, wantAnswers, closing)
	}
	// The closing receipts kept are the newest ones.
	if last := d.Receipts[len(d.Receipts)-1]; !last.Closed() || last.QuestionID != "D-0000000000000023" {
		t.Fatalf("newest closing receipt was dropped: %+v", last.QuestionID)
	}
	if len(d.PendingQuestions) != 1 || d.ReceiptsRetired || !d.ReceiptHistoryGapAt.IsZero() {
		t.Fatalf("pending %d, retired %v, gap %v", len(d.PendingQuestions), d.ReceiptsRetired, d.ReceiptHistoryGapAt)
	}
}

// With no closing receipts left, the oldest answers retire as before and
// mark the gap in the replay guard.
func TestDriftTrimRetiresOldestAnswersWhenNoClosingRemain(t *testing.T) {
	now := time.Date(2026, 11, 22, 3, 0, 0, 0, time.UTC)
	var d Drift
	for i := range maxDriftReceipts + 2 {
		d.Receipts = append(d.Receipts, trimReceipt(fmt.Sprintf("D-%016d", i), DriftAckOnce, now.Add(time.Duration(i)*time.Second), ""))
	}
	boundDriftReplies(&d)
	if len(d.Receipts) != maxDriftReceipts || d.Receipts[0].QuestionID != "D-0000000000000002" {
		t.Fatalf("kept %d, first %s", len(d.Receipts), d.Receipts[0].QuestionID)
	}
	if !d.ReceiptsRetired || !d.ReceiptHistoryGapAt.Equal(now.Add(time.Second)) {
		t.Fatalf("retired %v, gap %v", d.ReceiptsRetired, d.ReceiptHistoryGapAt)
	}
}
