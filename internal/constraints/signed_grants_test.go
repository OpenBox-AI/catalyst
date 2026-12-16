package constraints

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestMain(m *testing.M) { approvalsigtest.Main(m) }

// sealer is a grant record that can be signed for a session.
type sealer[T any] interface {
	sigKind() string
	sigFields(State) any
	withSig(string) T
}

func (l Latch) sigKind() string             { return sigLatch }
func (l Latch) sigFields(s State) any       { return l.fields(s) }
func (l Latch) withSig(sig string) Latch    { l.Sig = sig; return l }
func (x Suppression) sigKind() string       { return sigSuppression }
func (x Suppression) sigFields(s State) any { return x.fields(s) }
func (x Suppression) withSig(sig string) Suppression {
	x.Sig = sig
	return x
}
func (o Override) sigKind() string             { return sigOverride }
func (o Override) sigFields(s State) any       { return o.fields(s) }
func (o Override) withSig(sig string) Override { o.Sig = sig; return o }
func (c DriftConfirmation) sigKind() string    { return c.kind() }
func (c DriftConfirmation) sigFields(s State) any {
	return c.fields(s)
}
func (c DriftConfirmation) withSig(sig string) DriftConfirmation {
	c.Sig = sig
	return c
}

// signed is rec signed for s's session with the test key: the record as
// OpenBox signed it when it accepted (and, for a lasting kind, the
// developer confirmed) the answer.
func signed[T sealer[T]](t testing.TB, s State, rec T) T {
	t.Helper()
	msg, err := approvalsig.Message(rec.sigKind(), rec.sigFields(s))
	if err != nil {
		t.Fatal(err)
	}
	return rec.withSig(approvalsig.SignWith(approvalsigtest.PrivateKey, msg))
}

// driftAck is ApplyDriftAck for an answer that must not fail.
func driftAck(t testing.TB, s *State, form, reason string, r DriftResult) string {
	t.Helper()
	line, err := ApplyDriftAck(s, form, reason, r)
	if err != nil {
		t.Fatalf("ApplyDriftAck(%s): %v", form, err)
	}
	return line
}

// reuseAck is ApplyReuseAck for an answer that must not fail.
func reuseAck(t testing.TB, s *State, kind, reason string) string {
	t.Helper()
	line, err := ApplyReuseAck(s, kind, reason)
	if err != nil {
		t.Fatalf("ApplyReuseAck(%s): %v", kind, err)
	}
	return line
}

// elsewhere is s as another session of the same agent and checkout.
func elsewhere(s State) State {
	s.SessionID += "-other"
	return s
}

// grantVariants are the records a reader is offered for one grant: written
// with no signature, with a made-up one, signed and then edited, signed for
// another session, and the developer's own (signed for this session). Only
// the last may grant.
func grantVariants[T sealer[T]](t *testing.T, s State, rec T, unsigned func(T) T, forge func(T) T, edit func(T) T) map[string]T {
	t.Helper()
	return map[string]T{
		"unsigned":      unsigned(rec),
		"made-up":       forge(rec),
		"edited":        edit(signed(t, s, rec)),
		"other session": signed(t, elsewhere(s), rec),
		"developer":     signed(t, s, rec),
	}
}

func TestLatchGrantsOnlyWhenSignedForThisSession(t *testing.T) {
	w := newDemoWorkspace(t)
	_, ch := w.backendEdit()
	for name, l := range grantVariants(t, w.state, Latch{ConstraintUID: "uid-c2", Revision: 1, Reason: "r", At: time.Now().UTC()},
		func(l Latch) Latch { l.Sig = ""; return l },
		func(l Latch) Latch { l.Sig = "v1.forged"; return l },
		func(l Latch) Latch { l.Reason = "edited"; return l }) {
		s := w.state
		s.Latches = []Latch{l}
		d := Decide(s, ch, Attempt{ID: "a"})
		latchedC2 := !strings.Contains(displayIDs(d.Findings), "C-2")
		if latchedC2 != (name == "developer") {
			t.Errorf("%s latch: findings %s passed %s", name, displayIDs(d.Findings), displayIDs(d.Passed))
		}
	}
}

func TestSuppressionGrantsOnlyWhenSignedForThisSession(t *testing.T) {
	w := newDemoWorkspace(t)
	_, ch := w.backendEdit()
	var c2 Finding
	for _, f := range Decide(w.state, ch, Attempt{ID: "x"}).Findings {
		if f.DisplayID == "C-2" {
			c2 = f
		}
	}
	if c2.ConstraintUID == "" {
		t.Fatal("the backend edit has no C-2 finding")
	}
	rec := Suppression{ConstraintUID: c2.ConstraintUID, Revision: 1, CheckKind: c2.Kind, Path: c2.Path, Fingerprint: c2.Fingerprint, At: time.Now().UTC()}
	for name, x := range grantVariants(t, w.state, rec,
		func(x Suppression) Suppression { x.Sig = ""; return x },
		func(x Suppression) Suppression { x.Sig = "v1.forged"; return x },
		func(x Suppression) Suppression { x.Reason = "edited"; return x }) {
		s := w.state
		s.Suppressions = []Suppression{x}
		d := Decide(s, ch, Attempt{ID: "y"})
		passed := !strings.Contains(displayIDs(d.Findings), "C-2")
		if passed != (name == "developer") {
			t.Errorf("%s suppression: findings %s", name, displayIDs(d.Findings))
		}
	}
}

func TestOverrideGrantsOnlyWhenSignedForThisSession(t *testing.T) {
	s := State{SessionID: "override-sig"}
	for name, o := range grantVariants(t, s, Override{Attempt: "fp", ConstraintUID: "u", Reason: "r", At: time.Now().UTC()},
		func(o Override) Override { o.Sig = ""; return o },
		func(o Override) Override { o.Sig = "v1.forged"; return o },
		func(o Override) Override { o.Attempt = "fp-edited"; return o }) {
		s.Overrides = []Override{o}
		got := overrideFor(s, o.Attempt, "u") >= 0
		if got != (name == "developer") {
			t.Errorf("%s override applies = %v", name, got)
		}
	}
}

// With the key unavailable an acknowledgement is refused with an error
// saying so (the hook shows it as the reply's line), and nothing is
// recorded: the findings stay pending and the call stays denied. Once the
// key is back the developer's answer grants.
func TestAckRefusedWhileTheKeyIsUnavailable(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	w := newDemoWorkspace(t)
	storeDenied(t, &w)
	scope := ScopeOf(w.state)
	for _, kind := range []string{AckException, AckWrong} {
		restore := approvalsigtest.Unavailable()
		r, err := ApplyAck(scope, []string{"C-2", "C-3"}, kind, "the backend DTO is shared")
		restore()
		if !errors.Is(err, errNotSigned) || !strings.Contains(err.Error(), "signing key is unavailable") || len(r.Latched)+len(r.Suppressed) != 0 {
			t.Fatalf("%s while unavailable: %+v %v", kind, r, err)
		}
		s, _ := Load(scope)
		if len(s.Latches)+len(s.Suppressions) != 0 || len(s.Pending) != 2 {
			t.Fatalf("%s while unavailable recorded: latches %+v suppressions %+v pending %+v", kind, s.Latches, s.Suppressions, s.Pending)
		}
	}
	if _, err := ApplyAck(scope, []string{"C-2", "C-3"}, AckException, "the backend DTO is shared"); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(scope)
	_, ch := w.backendEdit()
	if d := Decide(s, ch, Attempt{ID: "after"}); d.Deny {
		t.Fatalf("the developer's acknowledgement did not grant: %s", displayIDs(d.Findings))
	}
}

func TestReuseAckRefusedWhileTheKeyIsUnavailable(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	for _, result := range []string{ResultViolation, ResultUnavailable} {
		s := State{SessionID: "reuse-sig", Judged: &JudgedState{Pending: &PendingFinding{ConstraintUID: ReuseUID, Result: result,
			Attempt: "fp", Matches: []PendingMatch{{Path: "/r/src/components/NewButton.tsx", Fingerprint: "jfp"}}}}}
		restore := approvalsigtest.Unavailable()
		line := reuseAck(t, &s, ReuseAckException, "a different focus ring")
		restore()
		if !strings.Contains(line, "not acknowledged") || !strings.Contains(line, "nothing was recorded") {
			t.Fatalf("%s: line = %q", result, line)
		}
		if len(s.Suppressions)+len(s.Overrides) != 0 || s.Judged.Pending == nil {
			t.Fatalf("%s: a refused answer recorded %+v %+v", result, s.Suppressions, s.Overrides)
		}
		reuseAck(t, &s, ReuseAckException, "a different focus ring")
		granted := suppressed(s, ReuseUID, 0, KindJudged, "/r/src/components/NewButton.tsx", "jfp") || overrideFor(s, "fp", ReuseUID) >= 0
		if !granted {
			t.Fatalf("%s: the developer's answer did not grant", result)
		}
	}
}

func driftSigState(t *testing.T) State {
	t.Helper()
	s := State{SessionID: "drift-sig", Tool: "claude-code", AgentID: "agent", ProjectRoot: "/repo"}
	SetGoal(&s, "Edit the login page")
	return s
}

func TestDriftConfirmationGrantsOnlyWhenSignedForThisSession(t *testing.T) {
	s := driftSigState(t)
	rev, seg := s.EffectiveGoal().Revision, s.Drift.Segment
	now := time.Now().UTC()
	outside := DriftResult{Signals: []DriftSignal{{Kind: SignalOutsideArea, Dir: "src/api"}}}
	unsigned := func(c DriftConfirmation) DriftConfirmation { c.Sig = ""; return c }
	forge := func(c DriftConfirmation) DriftConfirmation { c.Sig = "v1.forged"; return c }
	cases := []struct {
		name    string
		rec     DriftConfirmation
		edit    func(DriftConfirmation) DriftConfirmation
		granted func(State) bool
	}{
		{"once", DriftConfirmation{Scope: ScopeOnce, ActionKey: "call", GoalRevision: rev, Segment: seg, Reason: "r", At: now},
			func(c DriftConfirmation) DriftConfirmation { c.ActionKey = "other"; return c },
			func(s State) bool { return HasDriftOnce(s, "call") || HasDriftOnce(s, "other") }},
		{"exception", DriftConfirmation{Scope: ScopeException, Kind: SignalOutsideArea, Dir: "src/api", GoalRevision: rev, Segment: seg, Reason: "r", At: now},
			func(c DriftConfirmation) DriftConfirmation { c.Dir = "src"; return c },
			func(s State) bool { return Confirmed(s, outside, "") }},
		{"task", DriftConfirmation{Scope: ScopeTask, Kind: SignalOutsideArea, Dir: "src/api", GoalRevision: rev, Segment: seg, Reason: "r", At: now},
			func(c DriftConfirmation) DriftConfirmation { c.Reason = "edited"; return c },
			func(s State) bool { return Confirmed(s, outside, "") }},
		{"held", DriftConfirmation{Scope: ScopeHeld, ActionKey: "call", Attempt: "fp", GoalRevision: rev, Segment: seg, Reason: "held", At: now},
			func(c DriftConfirmation) DriftConfirmation { c.Attempt = "fp-other"; return c },
			func(s State) bool { return HasHeldPass(s, "call", "fp") || HasHeldPass(s, "call", "fp-other") }},
	}
	for _, c := range cases {
		for name, rec := range grantVariants(t, s, c.rec, unsigned, forge, c.edit) {
			st := s
			st.Drift.Confirmations = []DriftConfirmation{rec}
			if got := c.granted(st); got != (name == "developer") {
				t.Errorf("%s %s confirmation grants = %v", name, c.name, got)
			}
		}
	}
}

// With the key unavailable a drift answer that would grant is refused with
// a line saying so, and the state is exactly as it was: no confirmation,
// receipt, goal change or closed question. decline grants nothing, so it
// needs no key.
func TestDriftAnswerRefusedWhileTheKeyIsUnavailable(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	for _, form := range []string{DriftAckOnce, DriftAckException, DriftAckWrong, DriftAckTask} {
		s := State{SessionID: "drift-unsigned"}
		SetGoal(&s, "Edit the login page")
		p := openReceiptQuestion(t, &s, "invoice", time.Now().UTC().Round(0))
		before, _ := json.Marshal(s)
		restore := approvalsigtest.Unavailable()
		out := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
			GoalRevision: p.Result.GoalRevision, Form: form, Reason: "also document the login page"})
		restore()
		if out.Status != DriftNotSigned || !strings.Contains(out.Line, "could not be signed") || !strings.Contains(out.Line, "Nothing was recorded") {
			t.Fatalf("%s: %+v", form, out)
		}
		if after, _ := json.Marshal(s); string(after) != string(before) {
			t.Fatalf("%s: a refused answer changed the state:\n%s\n%s", form, before, after)
		}
		if out := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
			GoalRevision: p.Result.GoalRevision, Form: form, Reason: "also document the login page"}); out.Status != DriftApplied {
			t.Fatalf("%s with the key back: %+v", form, out)
		}
	}
	s := State{SessionID: "drift-unsigned-legacy"}
	SetGoal(&s, "Edit the login page")
	p := openReceiptQuestion(t, &s, "invoice", time.Now().UTC().Round(0))
	before, _ := json.Marshal(s)
	restore := approvalsigtest.Unavailable()
	line := driftAck(t, &s, DriftAckOnce, "just this once", p.Result)
	declined := ResolveDrift(&s, DriftReply{SessionID: s.SessionID, QuestionID: p.ID, ExplicitID: true,
		GoalRevision: p.Result.GoalRevision, Form: DriftAckDecline, Reason: "no"})
	restore()
	if !strings.Contains(line, "could not be signed") {
		t.Fatalf("legacy once while unavailable: %q", line)
	}
	if declined.Status != DriftApplied {
		t.Fatalf("decline while unavailable: %+v", declined)
	}
	if after, _ := json.Marshal(s); strings.Contains(string(after), `"scope":"once"`) || string(after) == string(before) {
		t.Fatalf("legacy once recorded a grant, or decline recorded nothing: %s", after)
	}
}

// A held pass that cannot be signed is not recorded; the reminder is.
func TestHoldForReminderWithoutTheKeyRecordsNoPass(t *testing.T) {
	s := driftSigState(t)
	r := DriftResult{ActionKey: "call", Signals: []DriftSignal{{Kind: SignalOutsideArea, Dir: "src/api"}}}
	restore := approvalsigtest.Unavailable()
	HoldForReminder(&s, r, "fp", "", time.Now())
	restore()
	if HasHeldPass(s, "call", "fp") || len(s.Drift.Confirmations) != 0 {
		t.Fatalf("a held pass was recorded without a signature: %+v", s.Drift.Confirmations)
	}
	if !DriftReminded(s, r) {
		t.Fatal("the reminder was not recorded")
	}
	HoldForReminder(&s, r, "fp", "", time.Now())
	if !HasHeldPass(s, "call", "fp") {
		t.Fatal("the held pass was not recorded with the key")
	}
}

// A refine moves the confirmations of the old goal revision to the new one
// and signs them again, but only those that checked under the old one.
func TestGoalRefineResignsOnlyVerifiedConfirmations(t *testing.T) {
	s := driftSigState(t)
	rev, now := s.EffectiveGoal().Revision, time.Now().UTC()
	s.Drift.Confirmations = []DriftConfirmation{
		signed(t, s, DriftConfirmation{Scope: ScopeException, Kind: SignalDependencyManifest, GoalRevision: rev, Reason: "r", At: now}),
		{Scope: ScopeException, Kind: SignalTestRemoved, GoalRevision: rev, Reason: "forged", At: now, Sig: "v1.forged"},
	}
	setDeveloperGoal(&s, Goal{Text: "Edit the login page and its tests", Source: SourceCLI, Status: GoalActive}, lms.GoalRefine)
	if s.EffectiveGoal().Revision == rev {
		t.Fatal("the refine did not move the goal revision")
	}
	if !Confirmed(s, DriftResult{Signals: []DriftSignal{{Kind: SignalDependencyManifest}}}, "") {
		t.Fatal("the developer's exception did not carry to the refined goal")
	}
	if len(s.Drift.Confirmations) != 1 || Confirmed(s, DriftResult{Signals: []DriftSignal{{Kind: SignalTestRemoved}}}, "") {
		t.Fatalf("a forged exception was carried: %+v", s.Drift.Confirmations)
	}
}

// A refused call gives back the held pass it reserved only when the pass
// checks for this session.
func TestRefusedCallReturnsOnlyAVerifiedHeldPass(t *testing.T) {
	for _, genuine := range []bool{true, false} {
		s := driftSigState(t)
		held := DriftConfirmation{Scope: ScopeHeld, ActionKey: "call", Attempt: "fp", GoalRevision: s.EffectiveGoal().Revision,
			Segment: s.Drift.Segment, Reason: "held", At: time.Now().UTC()}
		if genuine {
			held = signed(t, s, held)
		} else {
			held.Sig = "v1.forged"
		}
		a, err := ProposeToolAttempt(&s, "k", "owner", "fp")
		if err != nil {
			t.Fatal(err)
		}
		a.DriftGrants = []DriftConfirmation{held}
		PutToolAttempt(&s, "k", a)
		SettleToolResponse(&s, "k", "owner", "fp", AttemptRefused, time.Now())
		if got := HasHeldPass(s, "call", "fp"); got != genuine || !genuine && len(s.Drift.Confirmations) != 0 {
			t.Fatalf("genuine=%v: held pass back = %v, confirmations %+v", genuine, got, s.Drift.Confirmations)
		}
	}
}

func TestAskContinueGrantsOnlyWhenSignedForThisSession(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	grant := func(s State) bool {
		id, _ := FindAskGrant(s, "rule-1", "rev-1", "in-1", "src/api/users.ts", "fp-1")
		return id != ""
	}
	t.Run("written", func(t *testing.T) {
		s := State{SessionID: "ask-sig"}
		a := openTestAsk(&s)
		s.Asks.Records[0].Answer, s.Asks.Records[0].AnsweredAt = AskContinue, askNow
		if grant(s) || ReserveAskGrant(&s, "k", &ToolAttempt{}, a.ID) {
			t.Fatal("a continue answer written into the state granted")
		}
		if _, standing := AskedAbout(s, "rule-1", "rev-1", "fp-1"); !standing || !AskOpen(s, s.Asks.Records[0]) {
			t.Fatal("the question with a written answer is not open")
		}
		if _, err := AnswerAsk(&s, a.ID, AskContinue, askNow); err != nil {
			t.Fatalf("the developer could not answer: %v", err)
		}
		if !grant(s) {
			t.Fatal("the developer's continue did not grant")
		}
	})
	t.Run("edited", func(t *testing.T) {
		s := State{SessionID: "ask-sig"}
		a := openTestAsk(&s)
		if _, err := AnswerAsk(&s, a.ID, AskContinue, askNow); err != nil {
			t.Fatal(err)
		}
		s.Asks.Records[0].InputDigest = "in-2"
		if id, _ := FindAskGrant(s, "rule-1", "rev-1", "in-2", "src/api/users.ts", "fp-1"); id != "" || grant(s) {
			t.Fatal("an edited continue answer granted")
		}
	})
	t.Run("other session", func(t *testing.T) {
		s := State{SessionID: "ask-sig"}
		a := openTestAsk(&s)
		if _, err := AnswerAsk(&s, a.ID, AskContinue, askNow); err != nil {
			t.Fatal(err)
		}
		other := elsewhere(s)
		if grant(other) || ReserveAskGrant(&other, "k", &ToolAttempt{}, a.ID) || !AskContinued(s, s.Asks.Records[0]) {
			t.Fatal("a continue answer granted in another session")
		}
	})
}

func TestAskAnswerRefusedWhileTheKeyIsUnavailable(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	s := State{SessionID: "ask-unsigned"}
	a := openTestAsk(&s)
	restore := approvalsigtest.Unavailable()
	_, err := AnswerAsk(&s, a.ID, AskContinue, askNow)
	_, stopErr := AnswerAsk(&s, openTestAsk(&s).ID, AskStop, askNow)
	restore()
	if err == nil || !strings.Contains(err.Error(), "could not be signed") {
		t.Fatalf("continue while unavailable: %v", err)
	}
	if r := s.Asks.Records[0]; r.Answer != "" || r.AnswerSig != "" {
		t.Fatalf("a refused continue was recorded: %+v", r)
	}
	if stopErr != nil || s.Asks.Records[1].Answer != AskStop {
		t.Fatalf("stop grants nothing and needs no key: %v %+v", stopErr, s.Asks.Records[1])
	}
	if _, err := AnswerAsk(&s, a.ID, AskContinue, askNow); err != nil || !AskContinued(s, s.Asks.Records[0]) {
		t.Fatalf("the developer's continue with the key back: %v", err)
	}
}

// A suppression is the confirmed session's own: no adoption carries it to
// another session, whether the developer really ran /clear or the seal and
// adoption fields of an unrelated session's file were forged to make it a
// candidate. The goal and constraints still carry.
func TestSuppressionsNeverCarryPastAdoption(t *testing.T) {
	isolate(t)
	now := time.Now()
	withSuppression := func(sid, root string) {
		t.Helper()
		if _, err := Update(scopeIn(root, sid), func(s *State) error {
			s.ContinueRequestedAt = now
			SetGoal(s, "goal of "+sid)
			AddConstraint(s, "rule of "+sid, SourceExtracted)
			s.Suppressions = []Suppression{signed(t, *s, Suppression{ConstraintUID: "u", Revision: 1, CheckKind: KindPathScope,
				Path: root + "/a", Fingerprint: "f1", At: now.UTC()})}
			if !s.Suppressions[0].valid(*s) {
				t.Fatal("the fixture suppression does not check")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	noSuppressions := func(when string, got State) {
		t.Helper()
		if len(got.Suppressions) != 0 {
			t.Fatalf("%s: suppressions carried into %s: %+v", when, got.SessionID, got.Suppressions)
		}
		if on, _ := Load(ScopeOf(got)); len(on.Suppressions) != 0 {
			t.Fatalf("%s: suppressions stored for %s: %+v", when, got.SessionID, on.Suppressions)
		}
	}

	// A real /clear.
	withSuppression("before-clear", "/work/s")
	prev := nowFn
	nowFn = func() time.Time { return now.Add(-time.Second) }
	err := Seal(sc("before-clear"), SealReasonClear)
	nowFn = prev
	if err != nil {
		t.Fatal(err)
	}
	got, ok := Adopt(scopeIn("/work/s", "after-clear"), now)
	if !ok || got.CarriedFrom != "before-clear" || got.EffectiveGoal().Text != "goal of before-clear" {
		t.Fatalf("Adopt after a clear = %+v %v", got, ok)
	}
	noSuppressions("after a clear", got)

	// An unrelated, still running session whose file is edited to look
	// freshly cleared and not yet adopted.
	withSuppression("unrelated", "/work/u")
	if _, err := Update(scopeIn("/work/u", "unrelated"), func(s *State) error {
		s.SealedAt, s.SealedReason, s.AdoptedBy = now.Add(-time.Second).UTC(), SealReasonClear, ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, ok = Adopt(scopeIn("/work/u", "victim"), now)
	if !ok || got.CarriedFrom != "unrelated" {
		t.Fatalf("Adopt of the forged seal = %+v %v", got, ok)
	}
	noSuppressions("after a forged seal", got)

	// The adopted state handed back by editing AdoptedBy away.
	if _, err := Update(scopeIn("/work/u", "unrelated"), func(s *State) error {
		s.SealedAt, s.AdoptedBy = now.Add(-time.Second).UTC(), ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, ok = Adopt(scopeIn("/work/u", "victim-2"), now)
	if !ok {
		t.Fatal("the re-released state was not adopted")
	}
	noSuppressions("after a forged AdoptedBy", got)
}
