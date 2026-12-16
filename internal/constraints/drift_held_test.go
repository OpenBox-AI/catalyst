package constraints

import (
	"slices"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// heldAttempt runs one call through drift the way the local gate does for an
// agent that cannot be told anything on a call that goes on: a call whose
// signals are all new is held once (the reminder rides on the deny), and the
// identical retry passes. It reports whether the call was held, passed or
// asked.
func heldAttempt(t *testing.T, sid, toolUseID, fingerprint string, ch []FileChange) (held, passed, asked bool) {
	t.Helper()
	key := ActionKey("edit_file", ch)
	now := time.Now().UTC().Round(0)
	if _, err := Update(sc(sid), func(s *State) error {
		r := DecideDrift(*s, ch, DriftConfig{}, key, Attempt{Fingerprint: fingerprint})
		switch {
		case !r.Asks():
			passed = true
			CommitDrift(s, r, false, "", now)
			SpendHeld(s, r, toolUseID, "", now)
		case !DriftReminded(*s, r):
			held = true
			HoldForReminder(s, r, fingerprint, "", now)
		default:
			asked = true
			CommitDrift(s, r, true, DriftReason(r, s.EffectiveGoal().AreaPaths), now)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return held, passed, asked
}

func flaggedPaths(t *testing.T, sid string) []string {
	t.Helper()
	s, _ := Load(sc(sid))
	var out []string
	for _, f := range s.Run.Flagged {
		out = append(out, f.Kind+" "+f.Path+" "+f.ToolUseID)
	}
	return out
}

// A held call is reminded at once but flagged only when its retry runs: a
// change the agent never makes is not reviewed.
func TestHeldCallPassesItsIdenticalRetryOnceAndIsFlaggedThen(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "held-retry"
	goalState(t, sid, ws, loginArea)
	api := []FileChange{fedit(fe, "src/api/auth.ts", "x")}

	if held, _, _ := heldAttempt(t, sid, "tu-1", "fp-a", api); !held {
		t.Fatal("the first outside edit was not held")
	}
	s, _ := Load(sc(sid))
	if !DriftReminded(s, DriftResult{Signals: []DriftSignal{{Kind: SignalOutsideArea, Dir: "src/api"}}}) {
		t.Fatal("the hold did not record the reminder")
	}
	if got := flaggedPaths(t, sid); len(got) != 0 {
		t.Fatalf("the hold flagged %v before the change ran", got)
	}
	if s.Drift.PendingQuestion != nil {
		t.Fatal("the hold opened a drift question")
	}

	if _, passed, _ := heldAttempt(t, sid, "tu-2", "fp-a", api); !passed {
		t.Fatal("the identical retry did not pass")
	}
	if got, want := flaggedPaths(t, sid), []string{"outside_area src/api/auth.ts tu-2"}; !slices.Equal(got, want) {
		t.Fatalf("flagged = %v, want %v", got, want)
	}
	if _, _, asked := heldAttempt(t, sid, "tu-3", "fp-a", api); !asked {
		t.Fatal("the pass was not spent: a third identical call did not ask")
	}
}

// The pass is bound to the exact call, not only to its normalised change: two
// opaque shell commands share an action key.
func TestHeldPassDoesNotLetADifferentCallThrough(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "held-other"
	goalState(t, sid, ws, loginArea)
	api := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
	heldAttempt(t, sid, "tu-1", "fp-a", api)
	if _, _, asked := heldAttempt(t, sid, "tu-2", "fp-b", api); !asked {
		t.Fatal("a different call with the same change used the held pass")
	}
}

// An unspent pass ends with the run: the developer's next prompt starts a run
// in which the same call asks as it does elsewhere.
func TestHeldPassEndsWithTheRun(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "held-run"
	goalState(t, sid, ws, loginArea)
	api := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
	heldAttempt(t, sid, "tu-1", "fp-a", api)
	startPromptRun(t, sid, "keep going")
	s, _ := Load(sc(sid))
	for _, c := range s.Drift.Confirmations {
		if c.Scope == ScopeHeld {
			t.Fatalf("a held pass survived the new run: %+v", c)
		}
	}
}

// A replaced goal drops the pass with every other confirmation of the old
// goal.
func TestHeldPassEndsWithAReplacedGoal(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "held-goal"
	goalState(t, sid, ws, loginArea)
	api := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
	heldAttempt(t, sid, "tu-1", "fp-a", api)
	if _, err := Update(sc(sid), func(s *State) error {
		prev := s.EffectiveGoal().Revision
		s.Extracted.Goal.Revision = prev + 1
		OnGoalOp(s, lms.GoalReplace, prev)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if held, _, _ := heldAttempt(t, sid, "tu-2", "fp-a", api); !held {
		t.Fatal("under a new goal the call should be held (reminded) again, not passed")
	}
}
