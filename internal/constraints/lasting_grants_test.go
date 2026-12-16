package constraints

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// needsConfirmation reports whether err hands a lasting grant of kind to
// the out-of-band confirmation.
func needsConfirmation(err error, kind string) bool {
	var need *approvalsig.NeedsConfirmation
	return errors.As(err, &need) && need.Kind == kind && need.Summary != ""
}

// In a hook (no confirmer) an acknowledgement makes nothing: the error
// hands the answer to the developer's confirmation, and the session keeps
// its pending findings with no latch or suppression.
func TestAckInAHookNeedsConfirmationAndRecordsNothing(t *testing.T) {
	w := newDemoWorkspace(t)
	storeDenied(t, &w)
	scope := ScopeOf(w.state)
	for kind, rec := range map[string]string{AckException: sigLatch, AckWrong: sigSuppression} {
		r, err := ApplyAck(scope, []string{"C-2", "C-3"}, kind, "the backend DTO is shared")
		if !needsConfirmation(err, rec) || len(r.Latched)+len(r.Suppressed) != 0 {
			t.Fatalf("%s in a hook = %+v, %v; want NeedsConfirmation for %s", kind, r, err, rec)
		}
		s, _ := Load(scope)
		if len(s.Latches)+len(s.Suppressions) != 0 || len(s.Pending) != 2 {
			t.Fatalf("%s in a hook recorded: latches %+v suppressions %+v pending %d", kind, s.Latches, s.Suppressions, len(s.Pending))
		}
	}
}

// One acknowledgement of several ids is confirmed once, with a summary
// naming each id and what it grants; declining records nothing.
func TestAckIsConfirmedOncePerAnswer(t *testing.T) {
	w := newDemoWorkspace(t)
	storeDenied(t, &w)
	scope := ScopeOf(w.state)

	declined := approvalsigtest.Confirmed(t, true)
	if _, err := ApplyAck(scope, []string{"C-2", "C-3"}, AckException, "shared DTO"); !errors.Is(err, errNotSigned) ||
		!errors.Is(err, approvalsigtest.ErrDeclined) {
		t.Fatalf("a declined acknowledgement = %v", err)
	}
	if s, _ := Load(scope); len(s.Latches) != 0 || len(s.Pending) != 2 {
		t.Fatalf("a declined acknowledgement recorded %+v", s.Latches)
	}
	if got := declined.Seen(); len(got) != 1 {
		t.Fatalf("declined confirmer asked %q", got)
	}

	asked := approvalsigtest.Confirmed(t, false)
	if _, err := ApplyAck(scope, []string{"C-2", "C-3"}, AckException, "shared DTO"); err != nil {
		t.Fatal(err)
	}
	got := asked.Seen()
	if len(got) != 1 || !strings.HasPrefix(got[0], sigLatch+": Acknowledge C-2 ") || !strings.Contains(got[0], "; C-3 ") ||
		!strings.Contains(got[0], "as an exception for this session") || len([]rune(got[0])) > len(sigLatch)+2+maxAnswerSummary {
		t.Fatalf("the developer was asked %q", got)
	}
	s, _ := Load(scope)
	if len(s.Latches) != 2 || !latched(s, s.Latches[0].ConstraintUID, 1) || !latched(s, s.Latches[1].ConstraintUID, 1) {
		t.Fatalf("latches after the confirmed answer: %+v", s.Latches)
	}
}

// A reuse answer in a hook records nothing and hands the answer on.
func TestReuseAckInAHookNeedsConfirmationAndRecordsNothing(t *testing.T) {
	for result, kind := range map[string]string{ResultViolation: sigSuppression, ResultUnavailable: sigOverride} {
		s := State{SessionID: "reuse-hook", Judged: &JudgedState{Pending: &PendingFinding{ConstraintUID: ReuseUID, Result: result,
			Attempt: "fp", Matches: []PendingMatch{{Path: "/r/src/components/NewButton.tsx", Fingerprint: "jfp"}}}}}
		before, _ := json.Marshal(s)
		line, err := ApplyReuseAck(&s, ReuseAckException, "a different focus ring")
		if line != "" || !needsConfirmation(err, kind) {
			t.Fatalf("%s: %q, %v", result, line, err)
		}
		if after, _ := json.Marshal(s); string(after) != string(before) {
			t.Fatalf("%s: the state changed:\n%s\n%s", result, before, after)
		}
	}
}

// A drift exception, wrong or task answer in a hook records nothing and
// says why; a once answer is one-time and is still recorded from the
// typed reply.
func TestDriftAnswerInAHookNeedsConfirmationExceptOnce(t *testing.T) {
	for _, form := range []string{DriftAckException, DriftAckWrong, DriftAckTask} {
		s := State{SessionID: "drift-hook"}
		SetGoal(&s, "Edit the login page")
		p := openReceiptQuestion(t, &s, "invoice", time.Now().UTC().Round(0))
		before, _ := json.Marshal(s)
		out := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
			GoalRevision: p.Result.GoalRevision, Form: form, Reason: "also document the login page"})
		if out.Status != DriftNeedsConfirmation || !needsConfirmation(out.Err, sigDriftLasting) {
			t.Fatalf("%s in a hook: %+v", form, out)
		}
		if after, _ := json.Marshal(s); string(after) != string(before) {
			t.Fatalf("%s in a hook changed the state:\n%s\n%s", form, before, after)
		}
		if _, err := ApplyDriftAck(&s, form, "also document the login page", p.Result); !needsConfirmation(err, sigDriftLasting) {
			t.Fatalf("legacy %s in a hook: %v", form, err)
		}
		if after, _ := json.Marshal(s); string(after) != string(before) {
			t.Fatalf("legacy %s in a hook changed the state", form)
		}
	}
	s := State{SessionID: "drift-hook-once"}
	SetGoal(&s, "Edit the login page")
	p := openReceiptQuestion(t, &s, "invoice", time.Now().UTC().Round(0))
	if out := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
		GoalRevision: p.Result.GoalRevision, Form: DriftAckOnce}); out.Status != DriftApplied || !HasDriftOnce(s, p.Result.ActionKey) {
		t.Fatalf("a once answer in a hook: %+v", out)
	}
}

// The confirmed drift answer asks once and names what it grants.
func TestDriftExceptionIsConfirmedWithItsSignals(t *testing.T) {
	asked := approvalsigtest.Confirmed(t, false)
	s := State{SessionID: "drift-confirmed"}
	SetGoal(&s, "Edit the login page")
	p := openReceiptQuestion(t, &s, "invoice", time.Now().UTC().Round(0))
	if out := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
		GoalRevision: p.Result.GoalRevision, Form: DriftAckException, Reason: "billing is in scope"}); out.Status != DriftApplied {
		t.Fatalf("confirmed exception: %+v", out)
	}
	want := sigDriftLasting + ": Acknowledge drift (" + describeSignals(p.Result) + ") as an exception until the goal changes"
	if got := asked.Seen(); !slices.Equal(got, []string{want}) {
		t.Fatalf("asked %q, want %q", got, want)
	}
}

// A drift once grant is signed by the hook under the non-lasting kind; the
// same record with its scope edited to an exception does not check, so a
// typed once can never become a lasting exception.
func TestHookSignedOnceCannotBecomeAnException(t *testing.T) {
	s := driftSigState(t)
	once, err := DriftConfirmation{Scope: ScopeOnce, Kind: SignalOutsideArea, Dir: "src/api", GoalRevision: s.EffectiveGoal().Revision,
		Segment: s.Drift.Segment, Reason: "r", At: time.Now().UTC()}.sealed(s)
	if err != nil {
		t.Fatal(err)
	}
	once.Scope = ScopeException
	s.Drift.Confirmations = []DriftConfirmation{once}
	if Confirmed(s, DriftResult{Signals: []DriftSignal{{Kind: SignalOutsideArea, Dir: "src/api"}}}, "") {
		t.Fatal("a once grant edited to an exception confirmed the signal")
	}
	if _, err := (DriftConfirmation{Scope: ScopeException}).sealed(s); err == nil {
		t.Fatal("a lasting confirmation was signed without the developer's confirmation")
	}
}

// A continue answer in a hook records nothing; stop needs no confirmation.
func TestAskContinueInAHookNeedsConfirmation(t *testing.T) {
	s := State{SessionID: "ask-hook"}
	a := openTestAsk(&s)
	if _, err := AnswerAsk(&s, a.ID, AskContinue, askNow); !needsConfirmation(err, sigAskAnswer) {
		t.Fatalf("continue in a hook: %v", err)
	}
	if r := s.Asks.Records[0]; r.Answer != "" || r.AnswerSig != "" || !AskOpen(s, r) {
		t.Fatalf("continue in a hook recorded %+v", r)
	}
	if _, err := AnswerAsk(&s, a.ID, AskStop, askNow); err != nil {
		t.Fatalf("stop in a hook: %v", err)
	}
}

// Moving a confirmed record (rebinding a confirmation to a refined goal)
// signs it again without asking the developer: they confirmed it when it
// was made.
func TestMovingConfirmedRecordsAsksNothing(t *testing.T) {
	asked := approvalsigtest.Confirmed(t, false)
	s := driftSigState(t)
	s.Drift.Confirmations = []DriftConfirmation{signed(t, s, DriftConfirmation{Scope: ScopeException, Kind: SignalDependencyManifest,
		GoalRevision: s.EffectiveGoal().Revision, Reason: "r", At: time.Now().UTC()})}
	setDeveloperGoal(&s, Goal{Text: "Edit the login page and its tests", Source: SourceCLI, Status: GoalActive}, lms.GoalRefine)
	if !Confirmed(s, DriftResult{Signals: []DriftSignal{{Kind: SignalDependencyManifest}}}, "") {
		t.Fatal("the confirmed exception did not move to the refined goal")
	}
	if got := asked.Seen(); len(got) != 0 {
		t.Fatalf("moving confirmed records asked the developer %q", got)
	}
}

// unsignaledQuestion opens a drift question about an action that could not
// be checked and names no signal, so a task answer to it makes no lasting
// record: only the goal changes.
func unsignaledQuestion(t *testing.T, s *State) DriftPending {
	t.Helper()
	r := DecideDrift(*s, nil, DriftConfig{}, "edit", Attempt{})
	r.Active, r.Unavailable = true, true
	p := CommitDrift(s, r, true, "Include this change?", time.Now())
	if p == nil || len(p.Result.Signals) != 0 {
		t.Fatalf("question = %+v", p)
	}
	return *p
}

// A task answer widens the goal, so it is confirmed even when it makes no
// lasting record: in a hook it changes nothing and hands the answer on; a
// declined confirmation changes nothing; a confirmed one asks once and
// applies. Both task forms: a scope clause and a plain direction.
func TestDriftTaskWithoutRecordsNeedsConfirmation(t *testing.T) {
	root, _ := driftRepo(t)
	patch, err := ParseDriftGoalPatch("Include cmd/openbox and desktop/src in this task. Continue.")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		reply func(DriftReply) DriftReply
		want  string
	}{
		{"scope clause", func(r DriftReply) DriftReply { r.Patch = patch; return r },
			`Widen the task to cmd/openbox, desktop/src: "Include cmd/openbox and desktop/src in this task"`},
		{"direction", func(r DriftReply) DriftReply { r.Reason = "rework the settings page"; return r },
			`Start a new task "rework the settings page"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := State{SessionID: "task-" + strings.ReplaceAll(tc.name, " ", "-"), ProjectRoot: root}
			SetGoal(&s, "Keep changes scoped")
			p := unsignaledQuestion(t, &s)
			reply := tc.reply(DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
				GoalRevision: p.Result.GoalRevision, Form: DriftAckTask})
			before, _ := json.Marshal(s)

			out := ResolveDrift(&s, reply)
			var need *approvalsig.NeedsConfirmation
			if out.Status != DriftNeedsConfirmation || !errors.As(out.Err, &need) || need.Kind != confirmDriftTask || need.Summary != tc.want {
				t.Fatalf("in a hook: %+v (%v), want NeedsConfirmation %q", out, need, tc.want)
			}
			if after, _ := json.Marshal(s); string(after) != string(before) {
				t.Fatalf("in a hook the state changed:\n%s\n%s", before, after)
			}

			declined := approvalsigtest.Confirmed(t, true)
			if out := ResolveDrift(&s, reply); out.Status != DriftNotSigned {
				t.Fatalf("declined: %+v", out)
			}
			if after, _ := json.Marshal(s); string(after) != string(before) || len(declined.Seen()) != 1 {
				t.Fatalf("declined: asked %q, state changed %v", declined.Seen(), string(after) != string(before))
			}

			asked := approvalsigtest.Confirmed(t, false)
			if out := ResolveDrift(&s, reply); out.Status != DriftApplied {
				t.Fatalf("confirmed: %+v", out)
			}
			if got := asked.Seen(); !slices.Equal(got, []string{confirmDriftTask + ": " + tc.want}) {
				t.Fatalf("asked %q", got)
			}
			if s.EffectiveGoal().Revision == p.Result.GoalRevision {
				t.Fatalf("the confirmed task did not apply: goal %+v", s.EffectiveGoal())
			}
		})
	}
}

// A task answer that also makes lasting records asks the developer once,
// for the goal change and the records together.
func TestDriftTaskWithRecordsAsksOnce(t *testing.T) {
	asked := approvalsigtest.Confirmed(t, false)
	s := State{SessionID: "task-records"}
	SetGoal(&s, "Edit the login page")
	p := openReceiptQuestion(t, &s, "invoice", time.Now().UTC().Round(0))
	if out := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
		GoalRevision: p.Result.GoalRevision, Form: DriftAckTask, Reason: "also document the login page"}); out.Status != DriftApplied {
		t.Fatalf("confirmed task: %+v", out)
	}
	want := sigDriftLasting + `: Start a new task "also document the login page"; drift (` + describeSignals(p.Result) + ") is not asked again in it"
	if got := asked.Seen(); !slices.Equal(got, []string{want}) {
		t.Fatalf("asked %q, want once %q", got, want)
	}
}
