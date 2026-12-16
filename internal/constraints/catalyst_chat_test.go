package constraints

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func catalystChatState() State {
	return State{SessionID: "catalyst-chat", Extracted: Memory{Goal: Goal{Text: "fixture goal", Revision: 1}}}
}

func askFixture(t *testing.T, s *State, action, basis string, now time.Time) CatalystQuestion {
	t.Helper()
	q, ok := AskCatalyst(s, CatalystQuestion{Action: action, Basis: basis, Findings: "findings", Summary: "Catalyst held a Bash action.", Refs: []string{"ref-" + action}}, now)
	if !ok || q.Sequence == 0 || !driftQuestionID.MatchString(q.ID) {
		t.Fatalf("ask %s = %+v, %v", action, q, ok)
	}
	return q
}

func TestCatalystChatSharesDriftNumbering(t *testing.T) {
	s := catalystChatState()
	s.Drift.QuestionSequence = 4
	now := time.Now()
	first := askFixture(t, &s, "a", "b", now)
	second := askFixture(t, &s, "c", "b", now)
	if first.Sequence != 5 || second.Sequence != 6 || s.Drift.QuestionSequence != 6 || first.ID == second.ID {
		t.Fatalf("parallel holds = %s, %s (sequence %d)", first.Label(), second.Label(), s.Drift.QuestionSequence)
	}
	// The same attempt held again is the same question, linked to both holds.
	again, _ := AskCatalyst(&s, CatalystQuestion{Action: "a", Basis: "b", Findings: "findings", Refs: []string{"ref-again"}}, now)
	if again.ID != first.ID || len(again.Refs) != 2 {
		t.Fatalf("repeat hold = %+v", again)
	}
	// Under another evaluation basis the old question can no longer release
	// it: it is replaced with a new number.
	changed, _ := AskCatalyst(&s, CatalystQuestion{Action: "a", Basis: "other", Findings: "findings"}, now)
	if changed.ID == first.ID || changed.Sequence != 7 || len(OpenCatalystQuestions(s)) != 2 {
		t.Fatalf("changed basis = %+v, open %+v", changed, OpenCatalystQuestions(s))
	}
	if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: first.ID, Form: CatalystOnce, EventID: "e1"}, now); r.Status != CatalystStale {
		t.Fatalf("a stale question was answered: %+v", r)
	}
}

func TestCatalystAllowOnceReleasesExactlyOneAttempt(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	q := askFixture(t, &s, "a", "b", now)
	res := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Form: CatalystOnce, EventID: "e1"}, now)
	if res.Status != CatalystApplied || len(OpenCatalystQuestions(s)) != 0 || !res.Receipt.Expires.Equal(res.Receipt.At.Add(CatalystReceiptLife)) {
		t.Fatalf("answer = %+v", res)
	}
	for _, other := range [][3]string{{"x", "b", "findings"}, {"a", "x", "findings"}, {"a", "b", "x"}} {
		if HasCatalystRelease(s, other[0], other[1], other[2], "", false, now) {
			t.Fatalf("the answer released a different attempt %v", other)
		}
	}
	if HasCatalystRelease(s, "a", "b", "findings", "", false, now.Add(CatalystReceiptLife)) {
		t.Fatal("an expired answer released the attempt")
	}
	if _, ok := TakeCatalystRelease(&s, "a", "b", "findings", "", false, now); !ok {
		t.Fatal("the answered attempt was not released")
	}
	if _, ok := TakeCatalystRelease(&s, "a", "b", "findings", "", false, now); ok {
		t.Fatal("one answer released two attempts")
	}
	// A redelivered prompt is the same answer; another answer to the same
	// question conflicts.
	if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Form: CatalystOnce, EventID: "e1"}, now); r.Status != CatalystAlreadyApplied {
		t.Fatalf("replay = %+v", r)
	}
	if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Form: CatalystDecline, EventID: "e2"}, now); r.Status != CatalystConflicting {
		t.Fatalf("contradicting answer = %+v", r)
	}
	if _, ok := TakeCatalystRelease(&s, "a", "b", "findings", "", false, now); ok {
		t.Fatal("a replayed answer released another attempt")
	}
}

func TestCatalystAnswerValidation(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	q := askFixture(t, &s, "a", "b", now)
	for name, a := range map[string]CatalystAnswer{
		"other session": {SessionID: "other", QuestionID: q.ID, Form: CatalystOnce},
		"unknown form":  {SessionID: s.SessionID, QuestionID: q.ID, Form: "always"},
		"malformed id":  {SessionID: s.SessionID, QuestionID: "Action 1", Form: CatalystOnce},
	} {
		if r := AnswerCatalyst(&s, a, now); r.Status != CatalystInvalid {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// A hold that bypasses a protection needs the explicit label.
	hard, _ := AskCatalyst(&s, CatalystQuestion{Action: "h", Basis: "b", Findings: "f", Bypass: "OpenBox's self-protection"}, now)
	if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: hard.ID, Form: CatalystOnce, EventID: "bare"}, now); r.Status != CatalystNeedsExplicit {
		t.Fatalf("bare answer to a hard block = %+v", r)
	}
	if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: hard.ID, Form: CatalystDecline, EventID: "no"}, now); r.Status != CatalystApplied {
		t.Fatalf("a bare No to a hard block = %+v", r)
	}
}

func TestCatalystDeclineBindsActionAndGoal(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	q := askFixture(t, &s, "a", "b", now)
	if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Form: CatalystDecline, EventID: "e"}, now); r.Status != CatalystApplied {
		t.Fatalf("decline = %+v", r)
	}
	if !CatalystDeclined(s, "a") || CatalystDeclined(s, "b") || HasCatalystRelease(s, "a", "b", "findings", "", false, now) {
		t.Fatal("the decline is not bound to the exact action")
	}
	if _, ok := AskCatalyst(&s, CatalystQuestion{Action: "a", Basis: "b"}, now); ok {
		t.Fatal("a declined action was asked again")
	}
	s.Extracted.Goal.Revision = 2
	if CatalystDeclined(s, "a") {
		t.Fatal("a decline outlived its goal")
	}
}

func TestClearCatalystChatKeepsDeclines(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	once := askFixture(t, &s, "a", "b", now)
	no := askFixture(t, &s, "c", "b", now)
	askFixture(t, &s, "e", "b", now)
	AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: once.ID, Form: CatalystOnce, EventID: "1"}, now)
	AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: no.ID, Form: CatalystDecline, EventID: "2"}, now)
	if !HasCatalystChatGrants(s, true) || !ClearCatalystChat(&s, true) {
		t.Fatal("nothing to clear")
	}
	if HasCatalystChatGrants(s, true) || HasCatalystRelease(s, "a", "b", "findings", "", false, now) || !CatalystDeclined(s, "c") || len(OpenCatalystQuestions(s)) != 0 {
		t.Fatalf("after the mode switch: %+v", s.CatalystChat)
	}
	if ClearCatalystChat(&s, true) {
		t.Fatal("a second clear changed the state")
	}
}

func TestCatalystChatIsBounded(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	for i := range 40 {
		q := askFixture(t, &s, "a"+strings.Repeat("x", i), "b", now)
		AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Form: CatalystOnce, EventID: q.ID}, now)
	}
	for i := range 40 {
		askFixture(t, &s, "q"+strings.Repeat("x", i), "b", now)
	}
	if len(s.CatalystChat.Questions) != maxCatalystQuestions || len(s.CatalystChat.Receipts) != maxCatalystReceipts {
		t.Fatalf("questions %d, receipts %d", len(s.CatalystChat.Questions), len(s.CatalystChat.Receipts))
	}
	long, _ := AskCatalyst(&s, CatalystQuestion{Action: "long", Summary: strings.Repeat("s", 4000), Bypass: strings.Repeat("b", 4000)}, now)
	if len(long.Summary) > maxCatalystSummary+8 || len(long.Bypass) > maxCatalystBypassText+8 {
		t.Fatalf("unbounded text: %d, %d", len(long.Summary), len(long.Bypass))
	}
}

// An older engine decodes the state without the chat list and keeps every
// other field; the field is omitted when empty.
func TestCatalystChatStateCompatibility(t *testing.T) {
	s := catalystChatState()
	empty, err := json.Marshal(s)
	if err != nil || strings.Contains(string(empty), "catalyst_chat") {
		t.Fatalf("empty chat serialized: %s, %v", empty, err)
	}
	askFixture(t, &s, "a", "b", time.Now())
	raw, err := json.Marshal(s)
	if err != nil || !strings.Contains(string(raw), `"catalyst_chat"`) {
		t.Fatalf("chat not serialized: %s, %v", raw, err)
	}
	var back State
	if err := json.Unmarshal(raw, &back); err != nil || len(OpenCatalystQuestions(back)) != 1 {
		t.Fatalf("round trip = %+v, %v", back.CatalystChat, err)
	}
}

// Pruning bounds the Allow once answers and never drops a recorded No: the
// declined action stays denied for the goal, however many answers follow.
func TestCatalystPruningKeepsEveryDecline(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	var declined []string
	for i := range 3 {
		action := "declined-" + strings.Repeat("x", i)
		q := askFixture(t, &s, action, "b", now)
		AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Form: CatalystDecline, EventID: q.ID}, now)
		declined = append(declined, action)
	}
	// More unspent Allow once answers than the list holds, none spent or
	// expired: the oldest of them go, not the declines before them.
	for i := range maxCatalystReceipts + 8 {
		q := askFixture(t, &s, "once-"+strings.Repeat("x", i), "b", now)
		AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Form: CatalystOnce, EventID: q.ID}, now)
	}
	if n := countFunc(s.CatalystChat.Receipts, func(r CatalystReceipt) bool { return r.Form == CatalystOnce }); n != maxCatalystReceipts || len(s.CatalystChat.Receipts) != n+len(declined) {
		t.Fatalf("Allow once receipts %d of %d, want %d beside the %d declines", n, len(s.CatalystChat.Receipts), maxCatalystReceipts, len(declined))
	}
	for _, action := range declined {
		if !CatalystDeclined(s, action) {
			t.Fatalf("pruning dropped the No for %s", action)
		}
		if _, ok := AskCatalyst(&s, CatalystQuestion{Action: action, Basis: "b", Findings: "findings"}, now); ok {
			t.Fatalf("the declined %s was asked again", action)
		}
	}
	if HasCatalystRelease(s, "once-", "b", "findings", "", false, now) || !HasCatalystRelease(s, "once-"+strings.Repeat("x", maxCatalystReceipts+7), "b", "findings", "", false, now) {
		t.Fatal("pruning kept an older Allow once over a newer one")
	}
	// Only declines left above the bound: all of them stay.
	for i := range maxCatalystReceipts + 4 {
		q := askFixture(t, &s, "no-"+strings.Repeat("x", i), "b", now)
		AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Form: CatalystDecline, EventID: q.ID}, now)
	}
	for _, action := range declined {
		if !CatalystDeclined(s, action) {
			t.Fatalf("a later run of declines dropped the No for %s", action)
		}
	}
	// A new goal ends them.
	s.Extracted.Goal.Revision = 2
	pruneCatalystChat(&s, now)
	if len(s.CatalystChat.Receipts) != 0 {
		t.Fatalf("receipts of an earlier goal kept: %d", len(s.CatalystChat.Receipts))
	}
}

// Declines do not count against the bound on Allow once answers: with the
// list full of them, a new Allow once is kept, reported as recorded and
// releases its attempt.
func TestCatalystAllowOnceIsKeptBesideManyDeclines(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	for i := range maxCatalystReceipts + 2 {
		q := askFixture(t, &s, "no-"+strings.Repeat("x", i), "b", now)
		if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Form: CatalystDecline, EventID: q.ID}, now); r.Status != CatalystApplied {
			t.Fatalf("decline %d = %+v", i, r)
		}
	}
	q := askFixture(t, &s, "allowed", "b", now)
	r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Form: CatalystOnce, EventID: q.ID}, now)
	if r.Status != CatalystApplied || !HasCatalystRelease(s, "allowed", "b", "findings", "", false, now) {
		t.Fatalf("Allow once beside %d declines = %+v, released %v", maxCatalystReceipts+2, r, HasCatalystRelease(s, "allowed", "b", "findings", "", false, now))
	}
	if !CatalystDeclined(s, "no-") {
		t.Fatal("the oldest decline was dropped")
	}
}

// A reply naming no action answers only the question the developer was
// just shown: the first prompt since it was asked, with no other question
// numbered after it.
func TestCatalystBareAnswerable(t *testing.T) {
	now := time.Now()
	fresh := func() (State, CatalystQuestion) {
		s := catalystChatState()
		s.Run.StartedAt = now.Add(-time.Minute)
		return s, askFixture(t, &s, "a", "b", now)
	}
	s, q := fresh()
	if !CatalystBareAnswerable(s, q) {
		t.Fatal("the first reply after the question cannot answer it")
	}
	MarkCatalystPrompt(&s, now.Add(time.Second))
	if CatalystBareAnswerable(s, q) {
		t.Fatal("a second reply after the question answered it")
	}
	s, q = fresh()
	askFixture(t, &s, "later", "b", now)
	if CatalystBareAnswerable(s, q) {
		t.Fatal("a reply answered a question with another asked after it")
	}
	s, q = fresh()
	s.Drift.QuestionSequence++ // a drift question asked since
	if CatalystBareAnswerable(s, q) {
		t.Fatal("a reply answered a question with a drift question asked after it")
	}
	s, q = fresh()
	s.Run.StartedAt = now.Add(time.Second)
	if CatalystBareAnswerable(s, q) {
		t.Fatal("a reply answered a question from an earlier run")
	}
	// A prompt before the question does not count against it.
	s, q = fresh()
	MarkCatalystPrompt(&s, now.Add(-time.Second))
	if !CatalystBareAnswerable(s, q) {
		t.Fatal("a prompt before the question kept the first reply after it from answering")
	}
}

// The explicit Allow once for a hard block is recorded only on the
// developer's out-of-band confirmation of what it releases: a hook, which
// cannot confirm, records nothing and gets the request to hand on; a
// declined confirmation records nothing. The confirmed receipt is signed,
// and a receipt whose signature does not check for this session, release
// or protection releases nothing.
func TestCatalystHardBlockReleaseNeedsTheOutOfBandConfirmation(t *testing.T) {
	s := catalystChatState()
	s.Tool, s.AgentID, s.ProjectRoot = "claude-code", "main", "/work/app"
	now := time.Now()
	hard, _ := AskCatalyst(&s, CatalystQuestion{Action: "h", Basis: "b", Findings: "f", Bypass: "OpenBox's self-protection", Summary: "Catalyst held a Bash action.",
		Subject: `Bash "rm -rf ~/.openbox" in /work/app`}, now)
	answer := CatalystAnswer{SessionID: s.SessionID, QuestionID: hard.ID, Form: CatalystOnce, Explicit: true, EventID: "explicit"}

	r := AnswerCatalyst(&s, answer, now)
	var nc *approvalsig.NeedsConfirmation
	if r.Status != CatalystNeedsConfirmation || !errors.As(r.Err, &nc) || !strings.Contains(nc.Summary, hard.Label()+`: Bash "rm -rf ~/.openbox" in /work/app. Bypasses OpenBox's self-protection.`) {
		t.Fatalf("explicit answer in a hook = %+v", r)
	}
	if len(s.CatalystChat.Receipts) != 0 || len(OpenCatalystQuestions(s)) != 1 || HasCatalystRelease(s, "h", "b", "f", "OpenBox's self-protection", false, now) {
		t.Fatal("an unconfirmed hard-block release was recorded")
	}

	declined := approvalsigtest.Confirmed(t, true)
	if r := AnswerCatalyst(&s, answer, now); r.Status != CatalystNeedsConfirmation || len(declined.Seen()) != 1 || len(s.CatalystChat.Receipts) != 0 {
		t.Fatalf("declined confirmation = %+v, asked %q", r, declined.Seen())
	}

	asked := approvalsigtest.Confirmed(t, false)
	r = AnswerCatalyst(&s, answer, now)
	if r.Status != CatalystApplied || r.Receipt.Sig == "" || !HasCatalystRelease(s, "h", "b", "f", "OpenBox's self-protection", false, now) {
		t.Fatalf("confirmed answer = %+v", r)
	}
	if seen := asked.Seen(); len(seen) != 1 || !strings.HasPrefix(seen[0], sigCatalystBypass+": ") {
		t.Fatalf("the developer was asked %q", seen)
	}
	for name, change := range map[string]func(*CatalystReceipt){
		"unsigned":           func(r *CatalystReceipt) { r.Sig = "" },
		"another action":     func(r *CatalystReceipt) { r.Action = "other" },
		"a later expiry":     func(r *CatalystReceipt) { r.Expires = r.Expires.Add(time.Hour) },
		"another protection": func(r *CatalystReceipt) { r.Bypass = "something else" },
		"another subject":    func(r *CatalystReceipt) { r.Subject = `Bash "ls"` },
	} {
		forged := s
		forged.CatalystChat.Receipts = append([]CatalystReceipt(nil), s.CatalystChat.Receipts...)
		change(&forged.CatalystChat.Receipts[0])
		action := forged.CatalystChat.Receipts[0].Action
		if HasCatalystRelease(forged, action, "b", "f", "OpenBox's self-protection", false, now) {
			t.Errorf("%s receipt released the attempt", name)
		}
	}
	other := s
	other.SessionID = "another-session"
	if HasCatalystRelease(other, "h", "b", "f", "OpenBox's self-protection", false, now) {
		t.Error("a receipt copied into another session released the attempt")
	}
	if _, ok := TakeCatalystRelease(&s, "h", "b", "f", "OpenBox's self-protection", false, now); !ok || HasCatalystRelease(s, "h", "b", "f", "OpenBox's self-protection", false, now) {
		t.Fatal("the confirmed release was not spent exactly once")
	}
}

// A confirmed hard-block release is spent once: a copy of the receipt, or
// the receipt with its spent mark cleared, releases nothing more, and a
// receipt signed without a nonce releases nothing.
func TestCatalystHardBlockReleaseCannotBeReplayed(t *testing.T) {
	const bypass = "OpenBox's self-protection"
	confirmed := func(t *testing.T) (State, time.Time) {
		t.Helper()
		s := catalystChatState()
		now := time.Now()
		hard, _ := AskCatalyst(&s, CatalystQuestion{Action: "h", Basis: "b", Findings: "f", Bypass: bypass, Subject: `Bash "rm -rf ~/.openbox"`}, now)
		approvalsigtest.Confirmed(t, false)
		if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: hard.ID, Form: CatalystOnce, Explicit: true}, now); r.Status != CatalystApplied || r.Receipt.Nonce == "" {
			t.Fatalf("confirmed answer = %+v", r)
		}
		return s, now
	}

	t.Run("a copy beside the receipt", func(t *testing.T) {
		s, now := confirmed(t)
		s.CatalystChat.Receipts = append(s.CatalystChat.Receipts, s.CatalystChat.Receipts[0])
		if HasCatalystRelease(s, "h", "b", "f", bypass, false, now) {
			t.Fatal("a copied receipt released the hard block")
		}
	})
	t.Run("a copy made after the spend", func(t *testing.T) {
		s, now := confirmed(t)
		unspent := s.CatalystChat.Receipts[0]
		if _, ok := TakeCatalystRelease(&s, "h", "b", "f", bypass, false, now); !ok {
			t.Fatal("the confirmed release was not spent")
		}
		s.CatalystChat.Receipts = append(s.CatalystChat.Receipts, unspent)
		if HasCatalystRelease(s, "h", "b", "f", bypass, false, now) {
			t.Fatal("a copy of the spent receipt released the hard block again")
		}
	})
	t.Run("the spent mark cleared", func(t *testing.T) {
		s, now := confirmed(t)
		if _, ok := TakeCatalystRelease(&s, "h", "b", "f", bypass, false, now); !ok {
			t.Fatal("the confirmed release was not spent")
		}
		s.CatalystChat.Receipts[0].Spent = time.Time{}
		if HasCatalystRelease(s, "h", "b", "f", bypass, false, now) {
			t.Fatal("clearing the spent mark released the hard block again")
		}
		// The spend outlives the receipt's pruning, and lapses with it.
		s.CatalystChat.Receipts = nil
		pruneCatalystChat(&s, now)
		if len(s.CatalystChat.Spent) != 1 {
			t.Fatalf("a live spend was pruned: %+v", s.CatalystChat.Spent)
		}
		pruneCatalystChat(&s, now.Add(CatalystReceiptLife))
		if len(s.CatalystChat.Spent) != 0 {
			t.Fatalf("a lapsed spend was kept: %+v", s.CatalystChat.Spent)
		}
	})
	t.Run("the nonce changed or removed", func(t *testing.T) {
		for _, nonce := range []string{"", NewUID()} {
			s, now := confirmed(t)
			s.CatalystChat.Receipts[0].Nonce = nonce
			if HasCatalystRelease(s, "h", "b", "f", bypass, false, now) {
				t.Fatalf("a receipt with nonce %q released the hard block", nonce)
			}
		}
	})
}

// A receipt releases only a hold that bypasses the protection it was given
// for: an ordinary Allow once does not release the same attempt once it has
// become a hard block, nor a hard-block release an ordinary hold.
func TestCatalystReleaseMatchesTheHoldsProtection(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	q := askFixture(t, &s, "a", "b", now)
	if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Form: CatalystOnce}, now); r.Status != CatalystApplied {
		t.Fatalf("ordinary answer = %+v", r)
	}
	if HasCatalystRelease(s, "a", "b", "findings", "a complete security scan", false, now) {
		t.Fatal("an ordinary Allow once released a hard block")
	}
	if !HasCatalystRelease(s, "a", "b", "findings", "", false, now) {
		t.Fatal("the ordinary Allow once no longer releases its own hold")
	}
	hard, _ := AskCatalyst(&s, CatalystQuestion{Action: "h", Basis: "b", Findings: "f", Bypass: "OpenBox's self-protection", Subject: `Bash "rm -rf ~/.openbox"`}, now)
	approvalsigtest.Confirmed(t, false)
	if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: hard.ID, Form: CatalystOnce, Explicit: true}, now); r.Status != CatalystApplied {
		t.Fatalf("hard-block answer = %+v", r)
	}
	if HasCatalystRelease(s, "h", "b", "f", "", false, now) || HasCatalystRelease(s, "h", "b", "f", "a complete security scan", false, now) {
		t.Fatal("a hard-block release counted for another hold")
	}
}

// A confirmed release is spent by its hold however long the protection text
// is, though the question and the receipt keep it cut; a hold whose text
// differs only past the cut is another protection.
func TestCatalystReleaseMatchesALongProtection(t *testing.T) {
	const selfProtection = "OpenBox's self-protection, which keeps the agent away from OpenBox's own files, settings, commands and protected paths"
	bypass := selfProtection + "; and the wait for the latest prompt's goal and session rules; and the rule that the security scan must cover the whole action"
	if n := len([]rune(bypass)); n != 244 {
		t.Fatalf("the protection text is %d runes, want 244", n)
	}
	s := catalystChatState()
	now := time.Now()
	hard, _ := AskCatalyst(&s, CatalystQuestion{Action: "h", Basis: "b", Findings: "f", Bypass: bypass, Protection: "self-protection, the goal wait",
		Subject: `Bash "rm -rf ~/.openbox" in …/app`}, now)
	if len([]rune(hard.Bypass)) > maxCatalystBypassText {
		t.Fatalf("the question kept %d runes of the protection", len([]rune(hard.Bypass)))
	}
	approvalsigtest.Confirmed(t, false)
	if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: hard.ID, Form: CatalystOnce, Explicit: true}, now); r.Status != CatalystApplied {
		t.Fatalf("confirmed answer = %+v", r)
	}
	if HasCatalystRelease(s, "h", "b", "f", bypass[:len(bypass)-1]+"!", false, now) {
		t.Fatal("a release counted for a protection that differs past the cut")
	}
	if _, ok := TakeCatalystRelease(&s, "h", "b", "f", bypass, false, now); !ok {
		t.Fatal("the confirmed release of a 244-rune protection was not spent")
	}
}

// The system prompt's text leads with the action and ends with the short
// protection label, and the longest subject and label always fit, so
// neither is cut.
func TestCatalystBypassSummaryLeadsWithTheAction(t *testing.T) {
	q := CatalystQuestion{Sequence: 18446744073709551615, Bypass: strings.Repeat("b", maxCatalystBypassText),
		Subject: strings.Repeat("s", MaxCatalystSubject), Protection: strings.Repeat("p", MaxCatalystProtection)}
	got := catalystBypassSummary(q)
	want := q.Label() + ": " + q.Subject + ". Bypasses " + q.Protection + "."
	if got != want || len([]rune(got)) > MaxCatalystConfirmSummary {
		t.Fatalf("summary = %d runes %q, want %q", len([]rune(got)), got, want)
	}
}

// What the system prompt shows for a hard block is the question the hook
// signed. A question whose subject, action or protection was edited in the
// session file is never shown or recorded, and the next hold of the action
// asks afresh under a new number.
func TestCatalystHardBlockSubjectIsSigned(t *testing.T) {
	const bypass = "OpenBox's self-protection"
	for name, edit := range map[string]func(*CatalystQuestion){
		"subject":    func(q *CatalystQuestion) { q.Subject = `Bash "npm run lint"` },
		"action":     func(q *CatalystQuestion) { q.Action = "other" },
		"protection": func(q *CatalystQuestion) { q.Protection = "nothing" },
		"unsigned":   func(q *CatalystQuestion) { q.SubjectSig = "" },
	} {
		t.Run(name, func(t *testing.T) {
			s := catalystChatState()
			now := time.Now()
			asked := CatalystQuestion{Action: "h", Basis: "b", Findings: "f", Bypass: bypass, Protection: "self-protection",
				Subject: `Bash "npm run lint && rm -rf ~/.openbox" in …/app`}
			hard, _ := AskCatalyst(&s, asked, now)
			if hard.SubjectSig == "" {
				t.Fatal("the hard block's question was not signed")
			}
			edit(&s.CatalystChat.Questions[0])
			confirm := approvalsigtest.Confirmed(t, false)
			r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: hard.ID, Form: CatalystOnce, Explicit: true}, now)
			if r.Status != CatalystUnverified || len(confirm.Seen()) != 0 || len(s.CatalystChat.Receipts) != 0 {
				t.Fatalf("an edited question = %+v, shown %q", r, confirm.Seen())
			}
			again, _ := AskCatalyst(&s, asked, now)
			if again.Sequence == hard.Sequence || again.SubjectSig == "" || again.Subject != asked.Subject {
				t.Fatalf("the edited question was asked again as %+v", again)
			}
		})
	}
}

// A hard block's question that does not say what the action is, even one
// the hook signed, is never confirmed: the system prompt would otherwise
// fall back to the hold's summary, which the signature does not cover.
// Nothing is shown and nothing is recorded.
func TestCatalystHardBlockWithNoSubjectIsRefused(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	hard, _ := AskCatalyst(&s, CatalystQuestion{Action: "h", Basis: "b", Findings: "f", Bypass: "OpenBox's self-protection",
		Protection: "self-protection", Summary: "Catalyst held a harmless lint run."}, now)
	if !hard.subjectSigned(s) {
		t.Fatal("the question was not signed")
	}
	confirm := approvalsigtest.Confirmed(t, false)
	r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: hard.ID, Form: CatalystOnce, Explicit: true}, now)
	if r.Status != CatalystUnverified || len(confirm.Seen()) != 0 || len(s.CatalystChat.Receipts) != 0 || HasCatalystRelease(s, "h", "b", "f", "OpenBox's self-protection", false, now) {
		t.Fatalf("a hard block with no subject = %+v, shown %q", r, confirm.Seen())
	}
	if summary := catalystBypassSummary(hard); strings.Contains(summary, hard.Summary) {
		t.Fatalf("the confirmation text falls back to the unsigned summary: %q", summary)
	}
}

// The consent window reads a hard block's release from its signed fields.
func TestCatalystBypassDescribesItsSignedFields(t *testing.T) {
	s := describeTestState()
	r := CatalystReceipt{QuestionID: "D-ABC", Sequence: 7, Action: "act", Basis: "basis", Findings: "find", GoalRevision: 2,
		Bypass: "OpenBox's self-protection", Protection: "self-protection", Subject: `Bash "rm -rf ~/.openbox" in …/app`,
		At: time.Unix(5, 0).UTC(), Expires: time.Unix(605, 0).UTC()}
	msg, err := approvalsig.Message(sigCatalystBypass, r.bypassFields(s))
	if err != nil {
		t.Fatal(err)
	}
	text, err := approvalsig.Describe(msg)
	if err != nil || !strings.HasPrefix(text, `Allow once: Action 7: "Bash \"rm -rf ~/.openbox\" in …/app"`) || !strings.Contains(text, `"self-protection"`) || !strings.Contains(text, `"OpenBox's self-protection"`) || !strings.Contains(text, `"act"`) || !strings.Contains(text, `"s-1"`) {
		t.Fatalf("description = %q, %v", text, err)
	}
}

// ShellRunDir resolves a shell tool's own workdir as self-protection does,
// and reports a named workdir it cannot resolve rather than passing it off
// as a folder: a relative one with no session directory, or one under ~
// with no home. A tool with no workdir runs in cwd.
func TestShellRunDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the rows use POSIX paths")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	input := func(fields map[string]string) json.RawMessage {
		raw, _ := json.Marshal(fields)
		return raw
	}
	for _, tc := range []struct {
		name, tool string
		input      json.RawMessage
		cwd, dir   string
		ok         bool
		noHome     bool
	}{
		{"absolute workdir", "bash", input(map[string]string{"command": "ls", "workdir": "/srv/app"}), "/work", "/srv/app", true, false},
		{"relative workdir", "bash", input(map[string]string{"command": "ls", "workdir": "sub"}), "/work", "/work/sub", true, false},
		{"workdir under ~", "bash", input(map[string]string{"command": "ls", "workdir": "~/app"}), "/work", home + "/app", true, false},
		{"no workdir", "bash", input(map[string]string{"command": "ls"}), "/work", "/work", true, false},
		{"not a shell tool", "Write", input(map[string]string{"file_path": "x", "workdir": "/srv"}), "/work", "/work", true, false},
		{"relative workdir, no session directory", "bash", input(map[string]string{"command": "ls", "workdir": "../.openbox"}), "", "../.openbox", false, false},
		{"workdir under ~, no home", "bash", input(map[string]string{"command": "ls", "workdir": "~/.openbox"}), "/work", "~/.openbox", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.noHome {
				t.Setenv("HOME", "")
			}
			dir, ok := ShellRunDir(tc.tool, tc.input, tc.cwd)
			if dir != filepath.Clean(tc.dir) || ok != tc.ok {
				t.Fatalf("ShellRunDir = %q, %t; want %q, %t", dir, ok, tc.dir, tc.ok)
			}
		})
	}
}

// A question asked while autonomous judging is ON is answered only by the
// developer's explicit "Action N: Allow once", is never a bare in-run
// question, and its Allow once releases the action only in the same mode.
func TestCatalystAutonomousQuestionMode(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	s.Run.StartedAt = now.Add(-time.Minute)
	q, ok := AskCatalyst(&s, CatalystQuestion{Action: "a", Basis: "b", Findings: "findings", Autonomous: true}, now)
	if !ok || !q.Autonomous {
		t.Fatalf("ask = %+v, %v", q, ok)
	}
	if len(InRunCatalystQuestions(s)) != 0 {
		t.Fatal("an autonomous question became a bare in-run question")
	}
	if _, ok := OpenCatalystQuestionFor(s, "a", "b", "findings", false); ok {
		t.Fatal("an autonomous question was found under the other mode")
	}
	if open, ok := OpenCatalystQuestionFor(s, "a", "b", "findings", true); !ok || open.ID != q.ID {
		t.Fatalf("open question = %+v, %v", open, ok)
	}
	// The same action asked in the other mode is another question, which
	// replaces it: an answer to one mode's question cannot release the other.
	off, _ := AskCatalyst(&s, CatalystQuestion{Action: "a", Basis: "b", Findings: "findings"}, now)
	if off.ID == q.ID || len(OpenCatalystQuestions(s)) != 1 {
		t.Fatalf("one question served both modes: %+v", OpenCatalystQuestions(s))
	}
	q, _ = AskCatalyst(&s, CatalystQuestion{Action: "a", Basis: "b", Findings: "findings", Autonomous: true}, now)
	if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Form: CatalystOnce, EventID: "bare"}, now); r.Status != CatalystNeedsExplicit {
		t.Fatalf("a bare answer released an autonomous question: %+v", r)
	}
	r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: q.ID, Form: CatalystOnce, Explicit: true, EventID: "typed"}, now)
	if r.Status != CatalystApplied || !r.Receipt.Autonomous {
		t.Fatalf("explicit answer = %+v", r)
	}
	if HasCatalystRelease(s, "a", "b", "findings", "", false, now) {
		t.Fatal("an autonomous answer released the action with judging OFF")
	}
	if HasCatalystChatGrants(s, true) || !HasCatalystChatGrants(s, false) {
		t.Fatal("the unspent autonomous Allow once is not counted as a grant of ON mode only")
	}
	if _, ok := TakeCatalystRelease(&s, "a", "b", "findings", "", true, now); !ok {
		t.Fatal("the autonomous answer did not release the action")
	}
	// Switching modes clears only the other mode's grants.
	AskCatalyst(&s, CatalystQuestion{Action: "d", Basis: "b", Findings: "findings"}, now)
	kept, _ := AskCatalyst(&s, CatalystQuestion{Action: "e", Basis: "b", Findings: "findings", Autonomous: true}, now)
	ClearCatalystChat(&s, true)
	if open := OpenCatalystQuestions(s); len(open) != 1 || open[0].ID != kept.ID {
		t.Fatalf("the switch to ON kept the wrong questions: %+v", open)
	}
}

func TestCloseCatalystQuestionsKeepsTheOtherMode(t *testing.T) {
	s := catalystChatState()
	now := time.Now()
	on, _ := AskCatalyst(&s, CatalystQuestion{Action: "a", Basis: "b", Findings: "f", Autonomous: true}, now)
	other, _ := AskCatalyst(&s, CatalystQuestion{Action: "c", Basis: "b", Findings: "f", Autonomous: true}, now)
	CloseCatalystQuestions(&s, "a", false, now)
	if len(OpenCatalystQuestions(s)) != 2 {
		t.Fatalf("closing the OFF-mode question closed an autonomous one: %+v", OpenCatalystQuestions(s))
	}
	CloseCatalystQuestions(&s, "a", true, now)
	open := OpenCatalystQuestions(s)
	if len(open) != 1 || open[0].ID != other.ID {
		t.Fatalf("open after closing %s = %+v", on.ID, open)
	}
	// The developer's unspent Allow once for an action the agent decided is
	// spent with it, so it cannot release a second run.
	if r := AnswerCatalyst(&s, CatalystAnswer{SessionID: s.SessionID, QuestionID: other.ID, Form: CatalystOnce, Explicit: true, EventID: "typed"}, now); r.Status != CatalystApplied {
		t.Fatalf("answer = %+v", r)
	}
	CloseCatalystQuestions(&s, "c", true, now)
	if HasCatalystRelease(s, "c", "b", "f", "", true, now) {
		t.Fatal("the developer's Allow once survived the agent's decision")
	}
}
