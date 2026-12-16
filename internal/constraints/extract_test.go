package constraints

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

const demoPrompt = "Rework the OpenBox login page to follow the OpenBox Design System. " +
	"Do not make any changes on example-backend, only work on frontend code."

// fakeExtractor answers extract calls from a function and records each call.
type fakeExtractor struct {
	mu    sync.Mutex
	calls []extractCall
	// sessions are the identities the requests carried, in order.
	sessions []lms.Session
	fn       func(sid string, p lms.ExtractPayload) (lms.ExtractResult, error)
}

type extractCall struct {
	sid string
	p   lms.ExtractPayload
}

func (f *fakeExtractor) Extract(_ context.Context, sess lms.Session, p lms.ExtractPayload) (lms.ExtractResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, extractCall{sess.SessionID, p})
	f.sessions = append(f.sessions, sess)
	f.mu.Unlock()
	return f.fn(sess.SessionID, p)
}

func demoResult(rev int) lms.ExtractResult {
	return lms.ExtractResult{
		Revision: rev, Op: lms.GoalReplace, Goal: "rework the OpenBox login page",
		NewConstraints: []string{"follow the OpenBox design system", "do not change example-backend", "only work on frontend code"},
	}
}

func activeTexts(s State) []string {
	var out []string
	for _, c := range s.AllConstraints() {
		if !c.Released {
			out = append(out, c.ID+" "+c.Text)
		}
	}
	return out
}

func mustQueue(t *testing.T, sid, prompt string) int {
	t.Helper()
	rev, err := QueuePrompt(scopeIn("/work/obx", sid), prompt)
	if err != nil {
		t.Fatalf("QueuePrompt: %v", err)
	}
	return rev
}

// Prompt A's extraction is still running when prompt B arrives. B's child
// sees both prompts and applies; A's late answer is for a revision that is
// no longer current and must change nothing.
func TestExtract_PromptACompletesAfterB_KeepsB(t *testing.T) {
	isolate(t)
	const sid = "sess-ab"
	revA := mustQueue(t, sid, demoPrompt)
	revB := mustQueue(t, sid, "Also keep the login page accessible.")
	if revA != 1 || revB != 2 {
		t.Fatalf("revisions = %d, %d; want 1, 2", revA, revB)
	}

	resB := demoResult(revB)
	resB.NewConstraints = append(resB.NewConstraints, "keep the login page accessible")
	if !ApplyExtraction(sc(sid), revB, resB) {
		t.Fatal("B's extraction for the current revision was not applied")
	}
	stale := lms.ExtractResult{Revision: revA, Op: lms.GoalReplace, Goal: "something else entirely", NewConstraints: []string{"a stale rule"}}
	if ApplyExtraction(sc(sid), revA, stale) {
		t.Fatal("A's late extraction applied over B's")
	}

	s, _ := Load(sc(sid))
	if s.Extracted.Goal.Text != "rework the OpenBox login page" || s.Extracted.Goal.Revision != 1 {
		t.Fatalf("goal = %+v, want B's goal at revision 1", s.Extracted.Goal)
	}
	want := []string{"C-1 follow the OpenBox design system", "C-2 do not change example-backend", "C-3 only work on frontend code", "C-4 keep the login page accessible"}
	if got := activeTexts(s); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("constraints = %q, want %q", got, want)
	}
	if s.PendingExtraction != nil {
		t.Fatalf("pending extraction left after apply: %+v", s.PendingExtraction)
	}
}

// A's extraction failed (helper unavailable); the next prompt's child sends
// A's prompt along with B's, so A's constraints are not lost.
func TestExtract_CoalescedPromptsKeepAConstraints(t *testing.T) {
	isolate(t)
	const sid = "sess-coalesce"
	revA := mustQueue(t, sid, demoPrompt)
	down := &fakeExtractor{fn: func(string, lms.ExtractPayload) (lms.ExtractResult, error) {
		return lms.ExtractResult{}, lms.Unavailable{Code: lms.UnavailableNoHelper}
	}}
	if err := RunExtraction(context.Background(), down, sc(sid), revA); err == nil {
		t.Fatal("RunExtraction with the helper down returned nil")
	}
	s, _ := Load(sc(sid))
	if s.PendingExtraction == nil || s.PendingExtraction.LastError != lms.UnavailableNoHelper {
		t.Fatalf("pending after failure = %+v, want the prompt kept with last_error %q", s.PendingExtraction, lms.UnavailableNoHelper)
	}

	revB := mustQueue(t, sid, "Always use the new button component.")
	up := &fakeExtractor{fn: func(_ string, p lms.ExtractPayload) (lms.ExtractResult, error) {
		if len(p.Prompts) != 2 || p.Prompts[0] != demoPrompt {
			return lms.ExtractResult{}, errors.New("coalesced prompts missing A")
		}
		r := demoResult(p.Revision)
		r.NewConstraints = append(r.NewConstraints, "use the new button component")
		return r, nil
	}}
	if err := RunExtraction(context.Background(), up, sc(sid), revB); err != nil {
		t.Fatalf("RunExtraction: %v", err)
	}
	if len(up.calls) != 1 || up.calls[0].p.Revision != revB || up.calls[0].p.Schema != lms.SchemaSessionGoal {
		t.Fatalf("extract calls = %+v", up.calls)
	}
	s, _ = Load(sc(sid))
	if got := activeTexts(s); len(got) != 4 || got[1] != "C-2 do not change example-backend" {
		t.Fatalf("constraints = %q, want A's three plus B's one", got)
	}
	if s.PendingExtraction != nil {
		t.Fatalf("pending left: %+v", s.PendingExtraction)
	}

	// A child for an older revision exits without calling the helper.
	old := &fakeExtractor{fn: func(string, lms.ExtractPayload) (lms.ExtractResult, error) {
		return lms.ExtractResult{}, errors.New("must not be called")
	}}
	mustQueue(t, sid, "next")
	if err := RunExtraction(context.Background(), old, sc(sid), revB); err != nil || len(old.calls) != 0 {
		t.Fatalf("stale child: err=%v calls=%d, want a silent exit", err, len(old.calls))
	}
}

// A status prompt ("continue") yields preserve: the goal, its revision and
// the constraint ids stay exactly as they were.
func TestExtract_StatusPromptPreservesGoalAndCounters(t *testing.T) {
	isolate(t)
	const sid = "sess-preserve"
	rev := mustQueue(t, sid, demoPrompt)
	if !ApplyExtraction(sc(sid), rev, demoResult(rev)) {
		t.Fatal("demo extraction not applied")
	}
	before, _ := Load(sc(sid))

	rev = mustQueue(t, sid, "continue")
	x := &fakeExtractor{fn: func(_ string, p lms.ExtractPayload) (lms.ExtractResult, error) {
		if p.CurrentGoal == nil || p.CurrentGoal.Text != "rework the OpenBox login page" || len(p.CurrentGoal.Constraints) != 3 {
			return lms.ExtractResult{}, errors.New("current goal not sent")
		}
		return lms.ExtractResult{Revision: p.Revision, Op: lms.GoalPreserve, Goal: p.CurrentGoal.Text}, nil
	}}
	if err := RunExtraction(context.Background(), x, sc(sid), rev); err != nil {
		t.Fatalf("RunExtraction: %v", err)
	}
	after, _ := Load(sc(sid))
	if after.Extracted.Goal.Revision != before.Extracted.Goal.Revision || after.Extracted.Goal.Text != before.Extracted.Goal.Text {
		t.Fatalf("goal moved on preserve: %+v -> %+v", before.Extracted.Goal, after.Extracted.Goal)
	}
	if strings.Join(activeTexts(after), "|") != strings.Join(activeTexts(before), "|") {
		t.Fatalf("constraints moved on preserve: %q -> %q", activeTexts(before), activeTexts(after))
	}
	if after.PromptRevision != 2 || after.PendingExtraction != nil {
		t.Fatalf("prompt revision %d pending %+v; want 2 and none", after.PromptRevision, after.PendingExtraction)
	}

	// A next prompt gets the next id, never a reused one.
	rev = mustQueue(t, sid, "and always support dark mode")
	r := lms.ExtractResult{Revision: rev, Op: lms.GoalRefine, Goal: "rework the OpenBox login page", NewConstraints: []string{"support dark mode"}}
	if !ApplyExtraction(sc(sid), rev, r) {
		t.Fatal("refine not applied")
	}
	s, _ := Load(sc(sid))
	if last := s.Extracted.Constraints[len(s.Extracted.Constraints)-1]; last.ID != "C-4" || s.Extracted.Goal.Revision != 2 {
		t.Fatalf("after refine: last constraint %+v goal rev %d; want C-4 and 2", last, s.Extracted.Goal.Revision)
	}
}

// Two coding sessions never see each other's prompts or results.
func TestExtract_TwoSessionsIsolated(t *testing.T) {
	isolate(t)
	revA := mustQueue(t, "sess-1", demoPrompt)
	revB := mustQueue(t, "sess-2", "Write the release notes for 1.4. Keep it under one page.")
	x := &fakeExtractor{fn: func(sid string, p lms.ExtractPayload) (lms.ExtractResult, error) {
		if sid == "sess-1" {
			return demoResult(p.Revision), nil
		}
		return lms.ExtractResult{Revision: p.Revision, Op: lms.GoalReplace, Goal: "write the release notes", NewConstraints: []string{"keep it under one page"}}, nil
	}}
	if err := RunExtraction(context.Background(), x, sc("sess-1"), revA); err != nil {
		t.Fatal(err)
	}
	if err := RunExtraction(context.Background(), x, sc("sess-2"), revB); err != nil {
		t.Fatal(err)
	}
	for _, c := range x.calls {
		for _, p := range c.p.Prompts {
			if (c.sid == "sess-1") != (p == demoPrompt) {
				t.Fatalf("session %s was sent prompt %q", c.sid, p)
			}
		}
	}
	a, _ := Load(sc("sess-1"))
	b, _ := Load(sc("sess-2"))
	if len(activeTexts(a)) != 3 || a.Extracted.Goal.Text != "rework the OpenBox login page" {
		t.Fatalf("session 1 = %+v", a)
	}
	if got := activeTexts(b); len(got) != 1 || got[0] != "C-1 keep it under one page" || b.Extracted.Goal.Text != "write the release notes" {
		t.Fatalf("session 2 = %q %+v", got, b.Extracted.Goal)
	}
	// Applying session 1's result to session 2's revision changes nothing in
	// session 1.
	rev := mustQueue(t, "sess-2", "go on")
	ApplyExtraction(sc("sess-2"), rev, lms.ExtractResult{Revision: rev, Op: lms.GoalComplete, Goal: "write the release notes"})
	a2, _ := Load(sc("sess-1"))
	if a2.Extracted.Goal.Status != GoalActive || a2.Extracted.Goal.Revision != a.Extracted.Goal.Revision {
		t.Fatalf("session 1 moved when session 2 completed: %+v", a2.Extracted.Goal)
	}
}

// released[] never lifts a constraint the developer added with the CLI.
func TestExtract_CLIConstraintNotReleased(t *testing.T) {
	isolate(t)
	const sid = "sess-cli"
	rev := mustQueue(t, sid, demoPrompt)
	ApplyExtraction(sc(sid), rev, demoResult(rev))
	if _, err := Update(sc(sid), func(s *State) error {
		AddConstraint(s, "never touch the payments module", SourceCLI)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rev = mustQueue(t, sid, "You may change example-backend and the payments module now.")
	r := lms.ExtractResult{Revision: rev, Op: lms.GoalRefine, Goal: "rework the OpenBox login page", Released: []string{"C-2", "C-4", "C-99"}}
	if !ApplyExtraction(sc(sid), rev, r) {
		t.Fatal("release not applied")
	}
	s, _ := Load(sc(sid))
	byID := map[string]Constraint{}
	for _, c := range s.AllConstraints() {
		byID[c.ID] = c
	}
	if !byID["C-2"].Released {
		t.Errorf("extracted C-2 not released: %+v", byID["C-2"])
	}
	if c := byID["C-4"]; c.Released || c.Source != SourceCLI {
		t.Errorf("CLI constraint C-4 = %+v, want it kept", c)
	}
	if len(s.AllConstraints()) != 4 {
		t.Errorf("constraints = %+v, want four (released ones are kept)", s.AllConstraints())
	}
}

func TestWaitApplied_TimesOutAt3s(t *testing.T) {
	isolate(t)
	const sid = "sess-wait"
	rev := mustQueue(t, sid, demoPrompt)
	start := time.Now()
	if WaitApplied(context.Background(), sc(sid), rev) {
		t.Fatal("WaitApplied reported applied while the extraction is pending")
	}
	if d := time.Since(start); d < 2900*time.Millisecond || d > 3600*time.Millisecond {
		t.Fatalf("WaitApplied returned after %v, want about 3s", d)
	}

	// Applied during the wait: it returns true promptly.
	go func() {
		time.Sleep(100 * time.Millisecond)
		ApplyExtraction(sc(sid), rev, demoResult(rev))
	}()
	start = time.Now()
	if !WaitApplied(context.Background(), sc(sid), rev) {
		t.Fatal("WaitApplied missed an extraction applied during the wait")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("WaitApplied took %v after the apply", d)
	}
}

// Extra coverage outside the Verify patterns.

func TestQueuePromptCapsPendingAndRecordsTheGap(t *testing.T) {
	isolate(t)
	const sid = "sess-cap"
	for i := range MaxPendingPrompts {
		mustQueue(t, sid, fmt.Sprintf("prompt %d", i))
	}
	s, _ := Load(sc(sid))
	if p := s.PendingExtraction; p == nil || len(p.Prompts) != MaxPendingPrompts || s.HistoryGap != "" {
		t.Fatalf("within the bound: pending = %+v, gap = %q; want all %d prompts and no gap", p, s.HistoryGap, MaxPendingPrompts)
	}
	mustQueue(t, sid, "the ninth prompt")
	s, _ = Load(sc(sid))
	p := s.PendingExtraction
	if len(p.Prompts) != MaxPendingPrompts || p.Prompts[0] != "prompt 1" || p.Prompts[len(p.Prompts)-1] != "the ninth prompt" {
		t.Fatalf("over the count bound: prompts = %q; want the oldest dropped and the newest kept", p.Prompts)
	}
	if s.HistoryGap != GapPendingLimit {
		t.Fatalf("dropped prompt left no history gap (gap = %q)", s.HistoryGap)
	}
	if p.ToRevision != MaxPendingPrompts+1 {
		t.Fatalf("pending revision = %d, want %d", p.ToRevision, MaxPendingPrompts+1)
	}
}

func TestQueuePromptByteBoundIsExplicit(t *testing.T) {
	isolate(t)
	const sid = "sess-bytes"
	big := strings.Repeat("a", 20<<10)
	mustQueue(t, sid, big)
	mustQueue(t, sid, strings.Repeat("b", 20<<10))
	s, _ := Load(sc(sid))
	if got := s.PendingExtraction.Prompts; len(got) != 1 || got[0][0] != 'b' || s.HistoryGap != GapPendingLimit {
		t.Fatalf("over the byte bound: %d prompts, gap %q; want only the newest and a gap", len(got), s.HistoryGap)
	}

	const sid2 = "sess-oversize"
	// 3-byte runes, so the cut must land on a rune boundary below the bound.
	mustQueue(t, sid2, strings.Repeat("界", (MaxPendingBytes/3)+100))
	s, _ = Load(sc(sid2))
	got := s.PendingExtraction.Prompts[0]
	if len(got) > MaxPendingBytes || !utf8.ValidString(got) || s.HistoryGap != GapPendingLimit {
		t.Fatalf("oversize prompt: %d bytes, valid UTF-8 %v, gap %q", len(got), utf8.ValidString(got), s.HistoryGap)
	}
	if s.ProjectRoot != testCheckout {
		t.Fatalf("project root = %q, want the scope's checkout", s.ProjectRoot)
	}
}

func TestApplyExtractionRejectsUnknownOpAndMismatchedRevision(t *testing.T) {
	isolate(t)
	const sid = "sess-bad"
	rev := mustQueue(t, sid, demoPrompt)
	if ApplyExtraction(sc(sid), rev, lms.ExtractResult{Revision: rev, Op: "explode"}) {
		t.Fatal("unknown op applied")
	}
	if ApplyExtraction(sc(sid), rev, lms.ExtractResult{Revision: rev + 1, Op: lms.GoalReplace, Goal: "x"}) {
		t.Fatal("result for another revision applied")
	}
	s, _ := Load(sc(sid))
	if s.PendingExtraction == nil {
		t.Fatal("pending cleared by a rejected result")
	}
}

func TestCLIMutations(t *testing.T) {
	var s State
	SetGoal(&s, "  ship the thing  ")
	if g := s.EffectiveGoal(); g.Text != "ship the thing" || g.Revision != 1 || g.Status != GoalActive || g.Source != SourceCLI {
		t.Fatalf("goal = %+v", g)
	}
	c1 := AddConstraint(&s, "no backend", SourceCLI)
	c2 := AddConstraint(&s, "tests first", SourceCLI)
	if c1.ID != "C-1" || c2.ID != "C-2" || len(c1.UID) != 32 || c1.UID == c2.UID {
		t.Fatalf("ids = %+v %+v", c1, c2)
	}
	if _, err := ReleaseConstraint(&s, "C-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := ReleaseConstraint(&s, "C-7"); err == nil {
		t.Fatal("releasing an unknown id succeeded")
	}
	if c3 := AddConstraint(&s, "third", SourceCLI); c3.ID != "C-3" {
		t.Fatalf("id reused: %+v", c3)
	}
}

// The extraction request carries the session's full identity and the exact
// prompt and goal revisions it was asked at, which the helper echoes back.
func TestExtract_RequestCarriesTheSessionIdentity(t *testing.T) {
	isolate(t)
	const sid = "sess-ident"
	rev := mustQueue(t, sid, demoPrompt)
	x := &fakeExtractor{fn: func(string, lms.ExtractPayload) (lms.ExtractResult, error) { return demoResult(rev), nil }}
	if err := RunExtraction(t.Context(), x, sc(sid), rev); err != nil {
		t.Fatal(err)
	}
	if len(x.sessions) != 1 {
		t.Fatalf("%d extraction requests, want 1", len(x.sessions))
	}
	want := lms.Session{Selection: lms.ResolveDefault(t.Context()), Provider: testTool, AgentID: testAgent, CheckoutKey: lms.CheckoutKey(testCheckout), SessionID: sid,
		PromptRevision: rev, GoalRevision: 0}
	if got := x.sessions[0]; got != want {
		t.Fatalf("request identity = %+v, want %+v", got, want)
	}
}

// A new prompt is not yet failed: the error of the previous prompt's
// extraction is cleared when the new prompt is queued, so drift defers to
// the goal the new prompt brings instead of checking against the old one.
func TestQueuedPromptClearsTheLastExtractionError(t *testing.T) {
	isolate(t)
	const sid = "sess-stale-error"
	rev := mustQueue(t, sid, demoPrompt)
	recordError(sc(sid), rev, lms.CodeTimeout)
	if s, _ := Load(sc(sid)); !extractionFailed(s) {
		t.Fatal("fixture: the failed extraction is not recorded")
	}
	mustQueue(t, sid, "now fix the API")
	s, _ := Load(sc(sid))
	if s.PendingExtraction == nil || s.PendingExtraction.LastError != "" || extractionFailed(s) {
		t.Fatalf("the new prompt inherited the old failure: %+v", s.PendingExtraction)
	}
}

// An extraction whose child never started is failed at once, so nothing
// waits for it.
func TestExtractionThatNeverStartedIsFailed(t *testing.T) {
	isolate(t)
	const sid = "sess-not-started"
	rev := mustQueue(t, sid, demoPrompt)
	RecordExtractionNotStarted(sc(sid), rev)
	s, _ := Load(sc(sid))
	if !extractionFailed(s) || s.PendingExtraction.LastError != CodeExtractionNotStarted {
		t.Fatalf("pending = %+v", s.PendingExtraction)
	}
	start := time.Now()
	if WaitApplied(context.Background(), sc(sid), rev) || time.Since(start) > time.Second {
		t.Fatalf("WaitApplied waited %v for an extraction that never started", time.Since(start))
	}
}

func TestRevisionOwnsSelectionThroughSettingsChanges(t *testing.T) {
	isolate(t)
	const sid = "selection-snapshot"
	first := mustQueue(t, sid, demoPrompt)
	old := lms.BuiltinPair(testTool)
	next := old
	next.Effort = lms.ModelDefault
	if err := lms.SaveInference(lms.InferenceConfig{Default: next, Agents: map[string]lms.Selection{testTool: next}}); err != nil {
		t.Fatal(err)
	}
	s, err := Load(sc(sid))
	if err != nil || LMSSession(s).Selection != old {
		t.Fatalf("queued selection changed: %+v %v", s.Selection, err)
	}
	second := mustQueue(t, sid, "Also add a login test.")
	if second <= first {
		t.Fatal("revision did not advance")
	}
	s, err = Load(sc(sid))
	if err != nil || LMSSession(s).Selection != next {
		t.Fatalf("coalesced revision: %+v %v", s.Selection, err)
	}
	// A pending revision from an older installation captures its pair on claim.
	if _, err = Update(sc(sid), func(st *State) error { st.Selection = lms.Selection{}; return nil }); err != nil {
		t.Fatal(err)
	}
	x := &fakeExtractor{fn: func(string, lms.ExtractPayload) (lms.ExtractResult, error) { return demoResult(second), nil }}
	if err := RunExtraction(t.Context(), x, sc(sid), second); err != nil {
		t.Fatal(err)
	}
	if len(x.sessions) != 1 || x.sessions[0].Selection != next {
		t.Fatalf("claim selected %+v", x.sessions)
	}
}

func TestJudgmentPinsHistoricalRevisionSelection(t *testing.T) {
	isolate(t)
	scope := sc("before-inference")
	s, err := Update(scope, func(st *State) error {
		st.PromptRevision = 3
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	first := TurnSelection(t.Context(), scope, s)
	next := first
	next.Effort = lms.ModelDefault
	if err := lms.SaveInference(lms.InferenceConfig{Default: next, Agents: map[string]lms.Selection{testTool: next}}); err != nil {
		t.Fatal(err)
	}
	// A second process may already have loaded the same empty snapshot.
	if got := TurnSelection(t.Context(), scope, s); got != first || got == next {
		t.Fatalf("selection on the same revision changed: %+v", got)
	}
	stored, err := Load(scope)
	if err != nil || stored.Selection != first {
		t.Fatalf("saved selection: %+v, %v", stored.Selection, err)
	}
}
