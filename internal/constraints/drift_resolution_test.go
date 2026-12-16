package constraints

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func TestAuthorizedReceiptDoesNotMintAnotherGrant(t *testing.T) {
	s := State{SessionID: "identity"}
	SetGoal(&s, "Keep changes scoped")
	now := time.Now()
	r := DecideDrift(s, nil, DriftConfig{}, "edit-a", Attempt{})
	r.Active, r.Unavailable = true, true
	q := CommitDrift(&s, r, true, "Question", now)
	if q == nil {
		t.Fatal("missing drift question")
	}
	receipt := DriftReceipt{QuestionID: q.ID, GoalRevision: r.GoalRevision, ActionKey: r.ActionKey}
	if !RecordAuthorizedDriftOnce(&s, receipt, now) || RecordAuthorizedDriftOnce(&s, receipt, now) {
		t.Fatal("approval receipt did not resolve exactly one question")
	}
	if len(PendingDriftQuestions(s)) != 0 || len(s.Drift.Receipts) != 1 || HasDriftOnce(s, r.ActionKey) {
		t.Fatal("settled approval left an open question or reusable grant")
	}
}

func TestDriftResolutionIdentity(t *testing.T) {
	s := State{SessionID: "identity"}
	SetGoal(&s, "Keep changes scoped")
	now := time.Now()
	decision := func(key string) DriftResult {
		r := DecideDrift(s, nil, DriftConfig{}, key, Attempt{})
		r.Active, r.Unavailable = true, true
		return r
	}
	open := func(key string) DriftPending {
		t.Helper()
		p := CommitDrift(&s, decision(key), true, "Question for "+key, now)
		if p == nil {
			t.Fatalf("no question for %s", key)
		}
		return *p
	}
	a := open("edit-a")
	p := CommitDrift(&s, decision("edit-a"), true, "Repeated question", now.Add(time.Second))
	if p == nil || p.ID != a.ID || p.Sequence == 0 || p.Sequence != a.Sequence || p.Question != a.Question || !p.At.Equal(now) {
		t.Fatalf("repeated denial replaced the original question: %+v", p)
	}
	b := open("edit-b")
	if b.ID == a.ID || len(PendingDriftQuestions(s)) != 2 {
		t.Fatalf("independent action replaced a pending question: %+v", s.Drift)
	}

	reply := DriftReply{SessionID: s.SessionID, GoalRevision: a.Result.GoalRevision, Form: DriftAckOnce,
		EventID: "prompt-1", Fingerprint: DriftReplyFingerprint("Allow this edit once"), Reason: "the API needs it"}
	if out := ResolveDrift(&s, reply); out.Status != DriftAmbiguous {
		t.Fatalf("unbound reply picked one of two questions: %+v", out)
	}
	reply.QuestionID = a.ID
	stale := decision("edit-a")
	if out := ResolveDrift(&s, reply); out.Status != DriftApplied || out.QuestionID != a.ID {
		t.Fatalf("once failed: %+v", out)
	}
	if p := CommitDrift(&s, stale, true, "Computed before approval", now); p != nil {
		t.Fatalf("stale decision reopened a question: %+v", p)
	}
	rebound := reply
	rebound.QuestionID = b.ID
	if out := ResolveDrift(&s, rebound); out.Status != DriftAlreadyApplied || out.QuestionID != a.ID {
		t.Fatalf("duplicate provider event rebound to a different question: %+v", out)
	}
	rebound.Fingerprint = DriftReplyFingerprint("Allow this other edit once")
	if out := ResolveDrift(&s, rebound); out.Status != DriftConflicting {
		t.Fatalf("changed content under a recorded provider event: %+v", out)
	}
	rebound.EventID, rebound.Fingerprint = "", reply.Fingerprint
	if out := ResolveDrift(&s, rebound); out.Status != DriftAlreadyApplied {
		t.Fatalf("reply text rebound to another question without an event ID: %+v", out)
	}
	if onceIndex(s, "edit-a") < 0 || onceIndex(s, "edit-b") >= 0 || len(s.Drift.Confirmations) != 1 {
		t.Fatalf("grant was duplicated or crossed actions: %+v", s.Drift.Confirmations)
	}
	retry := decision("edit-a")
	retry.Unavailable = false
	CommitDrift(&s, retry, false, "", now)
	if pending := PendingDriftQuestions(s); len(pending) != 1 || pending[0].ID != b.ID || onceIndex(s, "edit-a") < 0 {
		t.Fatalf("pass retired the wrong question or lost the answer: %+v", s.Drift)
	}
	// An older reader may omit the presentation counter while retaining the
	// decision revision. Its next action must still receive a new label.
	s.Drift.QuestionSequence = 0
	fresh := open("edit-a")
	if fresh.ID == a.ID || fresh.Sequence <= b.Sequence {
		t.Fatal("a new attempt reused a retired question identity or label")
	}
	// Passing under a changed condition retires only that pending action.
	retry = decision("edit-a")
	retry.Unavailable = false
	CommitDrift(&s, retry, false, "", now)
	if pending := PendingDriftQuestions(s); len(pending) != 1 || pending[0].ID != b.ID {
		t.Fatalf("pass did not retire just its own question: %+v", pending)
	}

	decline := DriftReply{SessionID: s.SessionID, QuestionID: b.ID, ExplicitID: true, GoalRevision: b.Result.GoalRevision, Form: DriftAckDecline}
	if out := ResolveDrift(&s, decline); out.Status != DriftApplied {
		t.Fatalf("decline failed: %+v", out)
	}
	denial := decision("edit-b")
	if p := CommitDrift(&s, denial, true, "Still out of scope", now); p != nil || !DriftDeclined(s, denial) {
		t.Fatalf("declined action reopened a question: %+v", p)
	}
	c := open("edit-c")
	SetGoal(&s, "Switch goals")
	reply.QuestionID, reply.ExplicitID, reply.EventID = c.ID, true, "prompt-2"
	reply.Fingerprint = DriftReplyFingerprint("Allow D-new once")
	if out := ResolveDrift(&s, reply); out.Status != DriftStale {
		t.Fatalf("approved question from a prior revision: %+v", out)
	}
}

func TestDriftResolutionIdentityIncompleteMutation(t *testing.T) {
	for _, coverage := range []string{CoveragePathOnly} {
		t.Run(coverage, func(t *testing.T) {
			root, fe := driftRepo(t)
			s := State{SessionID: "incomplete", ProjectRoot: root}
			SetGoal(&s, "Keep changes scoped")
			s.Extracted.Goal.AreaPaths = []string{loginArea}
			fc := fedit(fe, "src/api/auth.ts")
			fc.Coverage = coverage
			changes := []FileChange{fc}
			key := ActionKey("Bash", changes)
			now := time.Now()
			one := NewAttempt("Bash", json.RawMessage(`{"command":"first"}`), "", "first")
			two := NewAttempt("Bash", json.RawMessage(`{"command":"second"}`), "", "second")
			again := NewAttempt("Bash", json.RawMessage(`{ "command": "first" }`), "", "retry")
			p := CommitDrift(&s, DecideDrift(s, changes, DriftConfig{}, key, one), true, "Allow this edit?", now)
			out := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
				GoalRevision: p.Result.GoalRevision, Form: DriftAckOnce})
			if out.Status != DriftApplied {
				t.Fatalf("could not grant once: %+v", out)
			}
			if !DecideDrift(s, changes, DriftConfig{}, key, two).Asks() {
				t.Fatal("a different opaque input reused the first input's grant")
			}
			retry := DecideDrift(s, changes, DriftConfig{}, key, again)
			if retry.Asks() {
				t.Fatalf("equivalent opaque input could not retry: %+v", retry)
			}
			CommitDrift(&s, retry, false, "", now)
			if DecideDrift(s, changes, DriftConfig{}, key, one).Asks() {
				t.Fatal("the answered opaque input was asked again")
			}
		})
	}
}

func TestDriftResolutionIdentityBounds(t *testing.T) {
	s := State{SessionID: "bounds"}
	SetGoal(&s, "Keep changes scoped")
	now := time.Now()
	open := func(key string, files []string) *DriftPending {
		r := DecideDrift(s, nil, DriftConfig{}, key, Attempt{})
		r.Active, r.Unavailable, r.Files = true, true, files
		return CommitDrift(&s, r, true, "Allow this edit?", now.Add(time.Duration(s.Drift.DecisionRevision)*time.Second))
	}
	legacy := DriftPending{Question: "Legacy question", At: now,
		Result: DriftResult{Unavailable: true, GoalRevision: s.EffectiveGoal().Revision, ActionKey: "legacy"}}
	s.Drift.PendingQuestion = &legacy
	pending := PendingDriftQuestions(s)
	if len(pending) != 1 || pending[0].ID == "" || PendingDriftQuestions(s)[0].ID != pending[0].ID {
		t.Fatalf("legacy migration did not have a deterministic ID: %+v", pending)
	}
	for i := 0; i < maxDriftQuestions+3; i++ {
		if open(fmt.Sprintf("edit-%d", i), nil) == nil {
			t.Fatalf("missing question %d", i)
		}
	}
	if pending := PendingDriftQuestions(s); len(pending) != maxDriftQuestions || pending[0].Result.ActionKey != "edit-3" {
		t.Fatalf("oldest questions were not retired: %+v", pending)
	}
	if open("too large", []string{strings.Repeat("x", maxDriftReplyData)}) != nil {
		t.Fatal("an oversized question was returned as answerable")
	}
	ClearDriftQuestions(&s)
	for i := 0; i < maxDriftReceipts+3; i++ {
		p := open(fmt.Sprintf("receipt-%d", i), nil)
		out := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
			GoalRevision: p.Result.GoalRevision, Form: DriftAckDecline, Reason: fmt.Sprintf("reason %d", i)})
		if out.Status != DriftApplied {
			t.Fatalf("question %d: %+v", i, out)
		}
	}
	if len(s.Drift.Receipts) != maxDriftReceipts || !s.Drift.ReceiptsRetired || s.Drift.Receipts[0].ActionKey != "receipt-3" {
		t.Fatalf("oldest receipts were not retired: %+v", s.Drift)
	}
	p := open("after-retirement", nil)
	if out := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, GoalRevision: p.Result.GoalRevision, Form: DriftAckDecline,
		Reason: "reason 0"}); out.Status != DriftAmbiguous {
		t.Fatalf("old reply rebound after receipt retirement: %+v", out)
	}
	// An old writer can leave a single question too large for the new cap.
	ClearDriftQuestions(&s)
	legacy.Result.Files = []string{strings.Repeat("x", maxDriftReplyData)}
	s.Drift.PendingQuestion = &legacy
	if len(PendingDriftQuestions(s)) != 0 || open("fits", nil) == nil || driftReplyBytes(s.Drift) > maxDriftReplyData {
		t.Fatalf("oversized legacy question made new state unusable")
	}
	// Many individually valid questions can overflow the shared byte cap.
	for i := 0; i < maxDriftQuestions+3; i++ {
		open(fmt.Sprintf("large-%d", i), []string{strings.Repeat("y", 10<<10)})
	}
	if n := driftReplyBytes(s.Drift); n > maxDriftReplyData || len(s.Drift.PendingQuestions) >= maxDriftQuestions {
		t.Fatalf("question bytes were not bounded: %d bytes / %d questions", n, len(s.Drift.PendingQuestions))
	}
}

func TestDriftReceiptHistoryGapTimestamp(t *testing.T) {
	at := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	d := Drift{}
	for i := range maxDriftReceipts + 2 {
		d.Receipts = append(d.Receipts, DriftReceipt{At: at.Add(time.Duration(i) * time.Second)})
	}
	boundDriftReplies(&d)
	assertGapAt := func(want time.Time) {
		t.Helper()
		raw, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		var decoded struct {
			GapAt time.Time `json:"receipt_history_gap_at"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil || !decoded.GapAt.Equal(want) || !d.ReceiptsRetired {
			t.Fatalf("gap timestamp = %v, want %v, retired=%t, err=%v", decoded.GapAt, want, d.ReceiptsRetired, err)
		}
	}
	assertGapAt(at.Add(time.Second))
	boundDriftReplies(&d)
	assertGapAt(at.Add(time.Second))
	d.Receipts[0].Fingerprint = strings.Repeat("x", maxDriftReplyData)
	boundDriftReplies(&d)
	assertGapAt(at.Add(2 * time.Second))
}

func TestDriftTaskGoalPatch(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	ws, fe := driftRepo(t)
	s := State{SessionID: "task-patch", ProjectRoot: ws}
	s.Extracted.Goal = Goal{Text: "Keep changes scoped", Source: SourceExtracted, Status: GoalActive,
		Revision: 1, AreaPaths: []string{loginArea}, Requirements: []string{"Keep the login behavior"}}
	keep := AddConstraint(&s, "Do not modify protected files", SourceCLI)
	s.Accepted.Constraints[0].Check = &Check{Kind: KindPathScope, Status: CheckConfirmed, Root: ws,
		Deny: []string{filepath.Join(ws, "example-fe/src/api/protected.ts")}}
	before := s.EffectiveGoal()
	open := func() DriftPending {
		t.Helper()
		ch := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
		r := DecideDrift(s, ch, DriftConfig{}, ActionKey("Edit", ch), Attempt{})
		if !r.Asks() {
			r.Unavailable = true // observe an unsupported edit against the next revision
		}
		return *CommitDrift(&s, r, true, "Allow this API edit?", time.Now())
	}
	pending := open()
	approve := func(p DriftPending, text string) DriftResolution {
		t.Helper()
		patch, err := ParseDriftGoalPatch(text)
		if err != nil {
			t.Fatal(err)
		}
		return ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
			GoalRevision: p.Result.GoalRevision, Form: DriftAckTask, Patch: patch, Fingerprint: DriftReplyFingerprint(text)})
	}
	prompt := "Include example-fe/src/api, cmd/openbox and desktop/src in this task and continue. Do not touch desktop/src/config.ts."
	if out := approve(pending, prompt); out.Status != DriftApplied {
		t.Fatalf("scope patch failed: %+v", out)
	}
	g := s.EffectiveGoal()
	if !slices.Equal(g.CheckoutAreaPaths, []string{"example-fe/src/api", "cmd/openbox", "desktop/src"}) ||
		!slices.Contains(g.AreaPaths, loginArea) || g.Revision != before.Revision+1 || g.Source != SourceDriftReply ||
		!slices.Equal(g.Requirements, before.Requirements) || !slices.Equal(g.NonGoals, []string{"Do not touch desktop/src/config.ts"}) ||
		len(s.Accepted.Constraints) != 2 || s.Accepted.Constraints[0].UID != keep.UID || !s.InjectionPending {
		t.Fatalf("unexpected effective task: %+v / %+v", g, s.Accepted.Constraints)
	}
	for _, p := range []string{"example-fe/src/api/auth.ts", "cmd/openbox/main.go", "desktop/src/new.tsx"} {
		if r := EvaluateDrift(s, []FileChange{fedit(ws, p, "x")}, DriftConfig{}); slices.Contains(r.Kinds(), SignalOutsideArea) {
			t.Errorf("approved path %s is still outside the goal", p)
		}
	}
	for _, p := range []string{"example-fe/src/api/protected.ts", "desktop/src/config.ts"} {
		if d := Decide(s, []FileChange{fedit(ws, p, "x")}, Attempt{}); !d.Deny {
			t.Errorf("constraint on %s was bypassed by scope expansion", p)
		}
	}
	for _, p := range []string{"services/api.go", "vendor/other/desktop/src/other.tsx"} {
		if r := EvaluateDrift(s, []FileChange{fedit(ws, p, "x")}, DriftConfig{}); !slices.Contains(r.Kinds(), SignalOutsideArea) {
			t.Errorf("unrelated path %s was approved", p)
		}
	}

	next := open()
	raw, _ := json.Marshal(s)
	for _, text := range []string{
		"Check whether desktop/src belongs here",
		"Do not touch desktop/src",
		"Include ../desktop/src in this task",
		"Include docs in this task. Always check quality.",
		"Include docs but not private in this task",
		"Include this edit in this task",
	} {
		if _, err := ParseDriftGoalPatch(text); err == nil {
			t.Errorf("accepted ambiguous or unsafe scope %q", text)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(ws, "outside")); err != nil {
		t.Fatal(err)
	}
	if out := approve(next, "Include outside/new.ts in this task"); out.Status != DriftInvalid {
		t.Fatalf("a symlink ancestor escaped checkout: %+v", out)
	}
	if out := approve(pending, "Include internal/readindex in this task"); out.Status != DriftConflicting {
		t.Fatalf("answered question changed scope a second time: %+v", out)
	}
	after, _ := json.Marshal(s)
	if string(raw) != string(after) {
		t.Fatal("failed scope attempts mutated state")
	}
	if out := approve(next, "Include internal/readindex in this task"); out.Status != DriftApplied {
		t.Fatalf("second scope patch failed: %+v", out)
	}
	if s.EffectiveGoal().Text != "Include internal/readindex in this task" || len(s.Drift.GoalHistory) != 2 ||
		s.Drift.GoalHistory[0].Text != before.Text || s.Drift.GoalHistory[1].Text != g.Text ||
		len(s.EffectiveGoal().NonGoals) != 1 {
		t.Fatalf("goal history or omitted fields were lost: %+v / %+v", s.Drift.GoalHistory, s.EffectiveGoal())
	}
}

func TestDriftTaskGoalPatchWithContinuation(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	root, _ := driftRepo(t)
	s := State{SessionID: "continue", ProjectRoot: root}
	SetGoal(&s, "Keep changes scoped")
	r := DecideDrift(s, nil, DriftConfig{}, "edit", Attempt{})
	r.Active, r.Unavailable = true, true
	p := CommitDrift(&s, r, true, "Include this change?", time.Now())

	const prompt = "Include cmd/openbox, internal/readindex and desktop/src in this task. Keep build/ untouched. Continue."
	patch, err := ParseDriftGoalPatch(prompt)
	if err != nil {
		t.Fatal(err)
	}
	out := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
		GoalRevision: p.Result.GoalRevision, Form: DriftAckTask, Patch: patch})
	if out.Status != DriftApplied {
		t.Fatalf("scope and restriction were not applied together: %+v", out)
	}
	g := s.EffectiveGoal()
	if !slices.Equal(g.CheckoutAreaPaths, []string{"cmd/openbox", "internal/readindex", "desktop/src"}) ||
		!slices.Equal(g.NonGoals, []string{"Keep build/ untouched"}) {
		t.Fatalf("wrong enforced paths or non-goals: %+v", g)
	}
	if d := Decide(s, []FileChange{fedit(root, filepath.Join("build", "generated.txt"), "x")}, Attempt{}); !d.Deny {
		t.Fatal("the new build restriction was not enforced")
	}
}

func TestDriftTaskPatchConfirmsHeldSignals(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	for _, kind := range []string{SignalDependencyManifest, SignalTestRemoved, SignalFileCount, SignalGoalJudge, SignalUnavailable} {
		t.Run(kind, func(t *testing.T) {
			root := Canonical(t.TempDir())
			s := State{SessionID: "task-signals", ProjectRoot: root}
			SetGoal(&s, "Fix login")
			s.Extracted.Goal.AreaPaths = []string{"src/login/"}
			pending := DriftResult{Active: true, GoalRevision: s.EffectiveGoal().Revision, Segment: s.Drift.Segment, DecisionRevision: s.Drift.DecisionRevision, ActionKey: "held", Files: []string{filepath.Join(root, "src/api/auth.ts")}}
			if kind == SignalUnavailable {
				pending.Unavailable = true
			} else {
				pending.Signals = []DriftSignal{{Kind: kind, Path: "src/api/auth.ts", Dir: "src/api"}}
			}
			q := CommitDrift(&s, pending, true, "Include the API work?", time.Now())
			if q == nil {
				t.Fatal("no question")
			}
			result := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: q.ID, ExplicitID: true, GoalRevision: s.EffectiveGoal().Revision, Form: DriftAckTask, Reason: "include src/api/auth.ts in this task"})
			if result.Status != DriftApplied {
				t.Fatalf("task failed: %s", result.Line)
			}
			pending.GoalRevision = s.EffectiveGoal().Revision
			if !Confirmed(s, pending, pending.ActionKey) {
				t.Fatal("task approval did not cover the held signals")
			}
			if kind == SignalUnavailable {
				// The answer covers that exact call for the session, and
				// no other.
				if !Confirmed(s, pending, pending.ActionKey) || Confirmed(s, pending, "a-different-call") {
					t.Fatal("unavailable grant not kept for its own call, or leaked to another")
				}
			}
			if kind == SignalGoalJudge {
				pending.Signals[0].Dir = "src/billing"
				if Confirmed(s, pending, "other") {
					t.Fatal("goal approval escaped its directory")
				}
			}
		})
	}
}
