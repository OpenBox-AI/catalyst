package constraints

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// remindAttempt runs one mutating call through drift the way the local gate
// does in block mode: a call whose signals are all new reminds the agent and
// passes; a call with any signal already reminded asks. It reports which.
func remindAttempt(t *testing.T, sid, toolUseID string, ch []FileChange) (reminded, asked bool) {
	t.Helper()
	key := ActionKey("Edit", ch)
	now := time.Now().UTC().Round(0)
	if _, err := Update(sc(sid), func(s *State) error {
		r := DecideDrift(*s, ch, DriftConfig{}, key, Attempt{Fingerprint: key})
		switch {
		case !r.Asks():
			CommitDrift(s, r, false, "", now)
		case !DriftReminded(*s, r):
			reminded = true
			CommitDrift(s, r, false, "", now)
			RemindDrift(s, r, toolUseID, "", now)
		default:
			asked = true
			CountInterruption(s, CauseDrift)
			CommitDrift(s, r, true, DriftReason(r, s.EffectiveGoal().AreaPaths), now)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return reminded, asked
}

func TestDriftRemindersAndFlaggedChangesRoundTrip(t *testing.T) {
	isolate(t)
	const sid = "remind-json"
	at := time.Date(2026, 11, 12, 3, 0, 0, 0, time.UTC)
	want := State{
		Drift: Drift{Reminded: []DriftReminder{{Kind: SignalOutsideArea, Dir: "src/api", Goal: "abc", At: at}, {Kind: SignalUnavailable, Goal: "abc", At: at}}},
		Run:   Run{Flagged: []FlaggedChange{{Path: "src/api/auth.ts", Kind: SignalOutsideArea, Reason: SignalReason(DriftSignal{Kind: SignalOutsideArea}, nil), ToolUseID: "tu-1", At: at}}},
	}
	if _, err := Update(sc(sid), func(s *State) error {
		s.Drift.Reminded, s.Run = want.Drift.Reminded, want.Run
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := Load(sc(sid))
	if err != nil {
		t.Fatal(err)
	}
	want.Run.Flagged[0].ToolUseIDs = []string{"tu-1"}
	if !reflect.DeepEqual(got.Drift.Reminded, want.Drift.Reminded) || !reflect.DeepEqual(got.Run, want.Run) {
		t.Fatalf("round trip:\n got %+v %+v\nwant %+v %+v", got.Drift.Reminded, got.Run, want.Drift.Reminded, want.Run)
	}
	raw, _ := json.Marshal(got)
	for _, key := range []string{`"reminded":[`, `"run":{"flagged":[`, `"tool_use_id":"tu-1"`, `"tool_use_ids":["tu-1"]`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("stored state lacks %s: %s", key, raw)
		}
	}
	empty, _ := json.Marshal(State{})
	if strings.Contains(string(empty), `"run"`) || strings.Contains(string(empty), `"reminded"`) {
		t.Errorf("an empty state stores reminder fields: %s", empty)
	}
}

func TestDriftRemindsFirstThenAsksUnderTheSameGoal(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "remind-first"
	goalState(t, sid, ws, loginArea)
	steps := []struct {
		name, rel      string
		reminded, asks bool
	}{
		{"a new outside directory reminds", "src/api/auth.ts", true, false},
		{"the same directory again asks", "src/api/auth.ts", false, true},
		{"another file in that directory asks", "src/api/client.ts", false, true},
		{"a directory under it asks", "src/api/v2/token.ts", false, true},
		{"another outside directory reminds", "src/lib/util.ts", true, false},
		{"a first dependency manifest reminds", "package.json", true, false},
		{"another dependency manifest asks", "package-lock.json", false, true},
		{"an edit inside the goal's area neither", "src/components/pages/login/x.tsx", false, false},
	}
	for i, st := range steps {
		reminded, asked := remindAttempt(t, sid, "tu-"+st.rel, []FileChange{fedit(fe, st.rel, "x")})
		if reminded != st.reminded || asked != st.asks {
			t.Fatalf("step %d (%s): reminded %t asked %t", i, st.name, reminded, asked)
		}
	}
	s, _ := Load(sc(sid))
	var flagged []string
	for _, f := range s.Run.Flagged {
		if f.Reason == "" || f.ToolUseID != "tu-"+f.Path || f.At.IsZero() {
			t.Errorf("flagged change is incomplete: %+v", f)
		}
		flagged = append(flagged, f.Kind+" "+f.Path)
	}
	// package.json, at the repo root, is outside the login area too.
	want := []string{"outside_area src/api/auth.ts", "outside_area src/lib/util.ts", "outside_area package.json", "dependency_manifest package.json"}
	if !slices.Equal(flagged, want) {
		t.Fatalf("flagged = %v, want %v", flagged, want)
	}
	if s.Interruptions.ByCause[CauseDrift] != 4 {
		t.Fatalf("interruptions = %+v, want the four repeats", s.Interruptions)
	}
}

// Reminders are keyed to the goal's text and area, not to the revision a
// constraint-only change also moves.
func TestDriftRemindersFollowTheGoalNotItsRevision(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "remind-goal"
	goalState(t, sid, ws, loginArea)
	api := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
	if reminded, _ := remindAttempt(t, sid, "tu-1", api); !reminded {
		t.Fatal("the first outside edit did not remind")
	}
	revisionOf := func() int { s, _ := Load(sc(sid)); return s.EffectiveGoal().Revision }

	before := revisionOf()
	rev, _ := QueuePrompt(sc(sid), "drop the design system rule, and no new dependencies")
	if !ApplyExtraction(sc(sid), rev, lms.ExtractResult{Revision: rev, Op: lms.GoalRefine, Released: []string{"C-1"}, NonGoals: []string{"new dependencies"}}) {
		t.Fatal("constraint-only refine not applied")
	}
	if revisionOf() == before {
		t.Fatal("fixture: the constraint-only change did not move the goal revision")
	}
	if _, asked := remindAttempt(t, sid, "tu-2", api); !asked {
		t.Fatal("a constraint-only change reset the reminder")
	}

	if !applyOpResult(t, sid, lms.GoalRefine, "rework the OpenBox login page and its error states") {
		t.Fatal("text refine not applied")
	}
	if reminded, _ := remindAttempt(t, sid, "tu-3", api); !reminded {
		t.Fatal("a refine that changed the goal's text kept the old reminder")
	}

	if !applyOpResult(t, sid, lms.GoalRefine, "", "example-fe/src/components/ui/**") {
		t.Fatal("area refine not applied")
	}
	if reminded, _ := remindAttempt(t, sid, "tu-4", api); !reminded {
		t.Fatal("a refine that changed the goal's area kept the old reminder")
	}
}

func TestDriftRemindersResetWhenTheGoalIsReplacedOrSet(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "remind-replace"
	goalState(t, sid, ws, loginArea)
	api := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
	remindAttempt(t, sid, "tu-1", api)
	s, _ := Load(sc(sid))
	// The same words and area, stated again as a new task.
	if !applyOpResult(t, sid, lms.GoalReplace, s.EffectiveGoal().Text, loginArea) {
		t.Fatal("replace not applied")
	}
	if s, _ := Load(sc(sid)); s.Drift.Reminded != nil {
		t.Fatalf("reminders survived a replace: %+v", s.Drift.Reminded)
	}
	if reminded, _ := remindAttempt(t, sid, "tu-2", api); !reminded {
		t.Fatal("the signal did not remind again after the goal was replaced")
	}
	if _, err := Update(sc(sid), func(s *State) error {
		SetGoal(s, "fix the login form validation")
		s.Extracted.Goal.AreaPaths = []string{loginArea}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if reminded, _ := remindAttempt(t, sid, "tu-3", api); !reminded {
		t.Fatal("the signal did not remind again after the developer set the goal")
	}
}

// A change drift could not read is a silent note: it neither reminds nor
// asks, and its reason code is kept (Unchecked) for the record.
func TestUncheckableChangeIsASilentNote(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "remind-unavailable"
	goalState(t, sid, ws, loginArea)
	ch := Normalise("Bash", json.RawMessage(`{"command":"echo hi > \"$OUT\""}`), fe, nil)
	for _, id := range []string{"tu-1", "tu-2"} {
		if reminded, asked := remindAttempt(t, sid, id, ch); reminded || asked {
			t.Fatalf("%s: an uncheckable change reminded=%v asked=%v", id, reminded, asked)
		}
	}
	s, _ := Load(sc(sid))
	r := DecideDrift(s, ch, DriftConfig{}, ActionKey("Bash", ch), NewAttempt("Bash", nil, "", "tu-3"))
	if r.Asks() || r.Unchecked != ReasonUnsupportedMutation {
		t.Fatalf("decision = %+v", r)
	}
}

func TestAPromptStartsANewRun(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "remind-run"
	goalState(t, sid, ws, loginArea)
	remindAttempt(t, sid, "tu-1", []FileChange{fedit(fe, "src/api/auth.ts", "x")})
	if s, _ := Load(sc(sid)); len(s.Run.Flagged) != 1 {
		t.Fatalf("flagged = %+v", s.Run.Flagged)
	}
	startPromptRun(t, sid, "keep going")
	s, _ := Load(sc(sid))
	if s.Run.Flagged != nil {
		t.Fatalf("a new prompt kept the last run's flagged changes: %+v", s.Run.Flagged)
	}
	if len(s.Drift.Reminded) != 1 {
		t.Fatalf("a new prompt alone dropped the goal's reminders: %+v", s.Drift.Reminded)
	}
}

func TestRemindDriftPrunesRemindersOfAnotherGoal(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "remind-prune"
	goalState(t, sid, ws, loginArea)
	if _, err := Update(sc(sid), func(s *State) error {
		s.Drift.Reminded = []DriftReminder{{Kind: SignalDependencyManifest, Goal: "an earlier goal", At: time.Now()}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// An entry for another goal does not count as reminded...
	if reminded, _ := remindAttempt(t, sid, "tu-1", []FileChange{fedit(fe, "package.json", "{}")}); !reminded {
		t.Fatal("a reminder of another goal counted")
	}
	// ...and is dropped on the next write.
	s, _ := Load(sc(sid))
	for _, m := range s.Drift.Reminded {
		if m.Goal == "an earlier goal" {
			t.Fatalf("a reminder of another goal was kept: %+v", s.Drift.Reminded)
		}
	}
	if len(s.Drift.Reminded) == 0 {
		t.Fatal("the new reminder was not recorded")
	}
}

// A helper that is down must not turn area checks off: once the pending
// extraction has failed for the current prompt, drift checks against the
// last goal instead of deferring.
func TestFailedExtractionChecksAgainstTheLastGoal(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "drift-helper-down"
	goalState(t, sid, ws, loginArea)
	rev, err := QueuePrompt(scopeIn(ws, sid), "also the API")
	if err != nil {
		t.Fatal(err)
	}
	api := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
	s, _ := Load(sc(sid))
	if r := EvaluateDrift(s, api, DriftConfig{}); len(r.Signals) != 0 || len(r.Defer) != 1 {
		t.Fatalf("fixture: a pending extraction did not defer: %+v", r)
	}
	recordError(sc(sid), rev, lms.CodeTimeout)
	s, _ = Load(sc(sid))
	r := EvaluateDrift(s, api, DriftConfig{})
	if !slices.Equal(kinds(r), []string{SignalOutsideArea}) || len(r.Defer) != 0 {
		t.Fatalf("after the extraction failed: %+v, want outside_area against the last goal", r)
	}
}

// A reminder recorded for a call whose final answer is not known yet already
// counts (a parallel call with the same signal asks), and is made final or
// removed, with its flag, once the answer is known. A dropped reminder
// leaves the next identical signal a reminder again.
func TestPendingReminderIsKeptOrDroppedWithItsFlag(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "remind-pending"
	goalState(t, sid, ws, loginArea)
	ch := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
	pendingRemind := func(token string) DriftResult {
		var r DriftResult
		if _, err := Update(sc(sid), func(s *State) error {
			r = DecideDrift(*s, ch, DriftConfig{}, ActionKey("Edit", ch), Attempt{})
			RemindDrift(s, r, "tu-"+token, token, time.Now().UTC())
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	settle := func(token string, keep bool) {
		if _, err := Update(sc(sid), func(s *State) error { SettlePending(s, token, keep); return nil }); err != nil {
			t.Fatal(err)
		}
	}

	r := pendingRemind("p1")
	if s, _ := Load(sc(sid)); !DriftReminded(s, r) || len(s.Run.Flagged) != 1 || s.Run.Flagged[0].Pending != "p1" {
		t.Fatalf("a pending reminder does not count: reminded %+v flagged %+v", s.Drift.Reminded, s.Run.Flagged)
	}
	settle("p1", false)
	s, _ := Load(sc(sid))
	if DriftReminded(s, r) || s.Drift.Reminded != nil || s.Run.Flagged != nil {
		t.Fatalf("a dropped reminder left a trace: reminded %+v flagged %+v", s.Drift.Reminded, s.Run.Flagged)
	}

	r = pendingRemind("p2")
	settle("p2", true)
	s, _ = Load(sc(sid))
	if !DriftReminded(s, r) || len(s.Run.Flagged) != 1 || s.Run.Flagged[0].Pending != "" || s.Drift.Reminded[0].Pending != "" {
		t.Fatalf("a kept reminder: reminded %+v flagged %+v", s.Drift.Reminded, s.Run.Flagged)
	}
	settle("p2", false) // a later settle of a finished token changes nothing
	if s2, _ := Load(sc(sid)); !reflect.DeepEqual(s2.Run, s.Run) || !reflect.DeepEqual(s2.Drift.Reminded, s.Drift.Reminded) {
		t.Fatalf("settling a kept token again changed the state: %+v", s2.Run)
	}
}

// A held pass whose hold was never written is removed with its reminder.
func TestPendingHeldPassIsDroppedWithItsReminder(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "held-pending"
	goalState(t, sid, ws, loginArea)
	ch := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
	if _, err := Update(sc(sid), func(s *State) error {
		r := DecideDrift(*s, ch, DriftConfig{}, ActionKey("Edit", ch), Attempt{})
		HoldForReminder(s, r, "fp-a", "h1", time.Now().UTC())
		SettlePending(s, "h1", false)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if s, _ := Load(sc(sid)); s.Drift.Reminded != nil || s.Drift.Confirmations != nil {
		t.Fatalf("an unwritten hold left: reminded %+v confirmations %+v", s.Drift.Reminded, s.Drift.Confirmations)
	}
}

// Notify mode flags every drifting call; the run keeps one flag per file,
// kind and rule, so a long run's first flags are not pushed out by repeats.
// Another call's provisional flag does not stand in for this call's.
func TestFlagDriftKeepsOneFlagPerFileKindAndRule(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "flag-dedupe"
	goalState(t, sid, ws, loginArea)
	first := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
	if _, err := Update(sc(sid), func(s *State) error {
		r := DecideDrift(*s, first, DriftConfig{}, ActionKey("Edit", first), Attempt{})
		for i := range 3 * maxFlagged {
			FlagDrift(s, r, "tu-"+string(rune('a'+i%26)), "", time.Now().UTC())
		}
		FlagChange(s, FlaggedChange{Path: "src/api/other.ts", Kind: SignalOutsideArea, Pending: "other-call", At: time.Now().UTC()})
		FlagChange(s, FlaggedChange{Path: "src/api/other.ts", Kind: SignalOutsideArea, At: time.Now().UTC()})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(sc(sid))
	if len(s.Run.Flagged) != 3 || s.Run.Flagged[0].Path != "src/api/auth.ts" || s.Run.Flagged[0].ToolUseID != "tu-a" {
		t.Fatalf("flagged = %+v", s.Run.Flagged)
	}
}
