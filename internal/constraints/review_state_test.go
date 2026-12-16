package constraints

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The review state lives in the run: it round-trips, and the next prompt
// starts a run with no flags and no review.
func TestReviewStateRoundTripsAndResetsOnTheNextPrompt(t *testing.T) {
	isolate(t)
	const sid = "review-run"
	at := time.Date(2026, 11, 12, 3, 0, 0, 0, time.UTC)
	want := Run{
		Flagged:       []FlaggedChange{{Path: "src/api/auth.ts", Kind: SignalOutsideArea, Reason: "r", At: at}},
		ReviewSent:    true,
		ReviewFiles:   []string{"src/api/auth.ts"},
		ReviewChanged: []string{"src/api/auth.ts"},
		ReviewDone:    true,
		StartedAt:     at,
	}
	if _, err := Update(sc(sid), func(s *State) error { s.Run = want; return nil }); err != nil {
		t.Fatal(err)
	}
	got, _ := Load(sc(sid))
	if !reflect.DeepEqual(got.Run, want) {
		t.Fatalf("round trip = %+v", got.Run)
	}
	before := time.Now().UTC().Add(-time.Second)
	startPromptRun(t, sid, "next task")
	got, _ = Load(sc(sid))
	if got.Run.StartedAt.Before(before) {
		t.Fatalf("the new run has no start time: %+v", got.Run)
	}
	got.Run.StartedAt = time.Time{}
	if !reflect.DeepEqual(got.Run, Run{}) {
		t.Fatalf("the next prompt kept the run: %+v", got.Run)
	}
}

// startPromptRun starts the run the developer's prompt opens, as the
// prompt hook does, and reports whether the prompt was the review going on.
func startPromptRun(t *testing.T, sid, prompt string) bool {
	t.Helper()
	var continues bool
	if _, err := Update(sc(sid), func(s *State) error { continues = StartRun(s, prompt); return nil }); err != nil {
		t.Fatal(err)
	}
	return continues
}

// A prompt that is exactly the review text OpenBox sent (an agent that turns
// a Stop block's reason into a prompt) keeps the run: its flags, review mark
// and start stay. Any other prompt, even one that only quotes the review,
// starts a new run.
func TestReviewTextSentBackAsAPromptKeepsTheRun(t *testing.T) {
	isolate(t)
	const sid = "review-continues"
	const sent = "OpenBox: before you hand back, review the changes OpenBox flagged in this run:\n- src/api/auth.ts: is outside the area the goal covers (outside_area)."
	at := time.Date(2026, 11, 12, 3, 0, 0, 0, time.UTC)
	run := Run{
		Flagged:      []FlaggedChange{{Path: "src/api/auth.ts", Kind: SignalOutsideArea, Reason: "r", At: at}},
		ReviewSent:   true,
		ReviewFiles:  []string{"src/api/auth.ts"},
		ReviewReason: TextHash(sent),
		StartedAt:    at,
	}
	if _, err := Update(sc(sid), func(s *State) error { s.Run = run; return nil }); err != nil {
		t.Fatal(err)
	}
	if !startPromptRun(t, sid, sent) {
		t.Fatal("the review text was taken for a new prompt")
	}
	if got, _ := Load(sc(sid)); !reflect.DeepEqual(got.Run, run) {
		t.Fatalf("the review text changed the run: %+v", got.Run)
	}
	if startPromptRun(t, sid, sent+"\nAnd also fix the tests.") {
		t.Fatal("a prompt that only starts with the review text kept the run")
	}
	if got, _ := Load(sc(sid)); got.Run.ReviewSent || got.Run.Flagged != nil {
		t.Fatalf("a new prompt kept the run: %+v", got.Run)
	}
}

// While the review runs, a drift signal on a file the review named neither
// reminds nor asks: the agent is undoing its own change. The match is
// path-exact; another file still drifts as usual, and an uncheckable change
// still follows the normal rule.
func TestReviewFilesAreExemptFromDriftPathExactly(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "review-exempt"
	goalState(t, sid, ws, loginArea)
	remindAttempt(t, sid, "tu-1", []FileChange{fedit(fe, "src/api/auth.ts", "x")})
	if _, err := Update(sc(sid), func(s *State) error {
		s.Run.ReviewSent, s.Run.ReviewFiles = true, []string{"src/api/auth.ts"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(sc(sid))
	revert := []FileChange{fedit(fe, "src/api/auth.ts", "y")}
	if r := DecideDrift(s, revert, DriftConfig{}, ActionKey("Edit", revert), Attempt{}); r.Asks() {
		t.Fatalf("reverting a reviewed file drifted: %+v", r)
	}
	other := []FileChange{fedit(fe, "src/api/client.ts", "y")}
	if r := DecideDrift(s, other, DriftConfig{}, ActionKey("Edit", other), Attempt{}); !r.Asks() || !DriftReminded(s, r) {
		t.Fatalf("an unreviewed file in the same directory did not ask: %+v", r)
	}
	unavailable := Normalise("Bash", json.RawMessage(`{"command":"echo hi > \"$OUT\""}`), fe, nil)
	// An uncheckable change is a silent note during the review too: kept
	// (Unchecked) for the record and the review, never asked.
	if r := DecideDrift(s, unavailable, DriftConfig{}, ActionKey("Bash", unavailable), Attempt{}); r.Asks() || r.Unchecked == "" {
		t.Fatalf("an uncheckable change during the review = %+v", r)
	}
	// The exemption holds only while the review runs.
	s.Run.ReviewSent = false
	if r := DecideDrift(s, revert, DriftConfig{}, ActionKey("Edit", revert), Attempt{}); !r.Asks() {
		t.Fatalf("a reviewed file outside a review was exempt: %+v", r)
	}
}

// ReviewFiles never names the empty path an uncheckable flag carries.
func TestReviewFilesSkipChangesWithoutAPath(t *testing.T) {
	run := Run{Flagged: []FlaggedChange{
		{Kind: SignalUnavailable}, {Path: "a.ts", Kind: SignalOutsideArea}, {Path: "a.ts", Kind: SignalDependencyManifest}, {Path: "b.ts", Kind: FlagNotChecked},
	}}
	if got := run.FlaggedFiles(); !slices.Equal(got, []string{"a.ts", "b.ts"}) {
		t.Fatalf("flagged files = %q", got)
	}
}

// FlagChange keeps one flag per file and kind, so a source that flags every
// change cannot push the drift flags out.
func TestFlagChangeKeepsOnePerFileAndKind(t *testing.T) {
	var s State
	at := time.Now().UTC()
	for range 3 {
		FlagChange(&s, FlaggedChange{Path: "a.ts", Kind: FlagNotChecked, Reason: "r", At: at})
	}
	FlagChange(&s, FlaggedChange{Path: "a.ts", Kind: FlagJudgedAllowed, Reason: "r", At: at})
	FlagChange(&s, FlaggedChange{Kind: FlagNotChecked, Reason: "no path", At: at})
	if len(s.Run.Flagged) != 3 {
		t.Fatalf("flagged = %+v", s.Run.Flagged)
	}
}

// Notify mode flags a drifting change for the review without recording a
// reminder: it never asks, so there is nothing to escalate.
func TestFlagDriftRecordsNoReminder(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "flag-only"
	goalState(t, sid, ws, loginArea)
	ch := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
	if _, err := Update(sc(sid), func(s *State) error {
		FlagDrift(s, DecideDrift(*s, ch, DriftConfig{}, ActionKey("Edit", ch), Attempt{}), "tu-n", "", time.Now().UTC())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(sc(sid))
	if s.Drift.Reminded != nil || len(s.Run.Flagged) != 1 || s.Run.Flagged[0].Path != "src/api/auth.ts" {
		t.Fatalf("drift %+v run %+v", s.Drift.Reminded, s.Run)
	}
}

// RecordReviewChanges keeps the files changed while the review runs, once
// each, and nothing outside it.
func TestRecordReviewChanges(t *testing.T) {
	_, fe := driftRepo(t)
	s := State{ProjectRoot: fe}
	ch := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
	RecordReviewChanges(&s, ch)
	if s.Run.ReviewChanged != nil {
		t.Fatalf("recorded outside a review: %+v", s.Run)
	}
	s.Run.ReviewSent = true
	RecordReviewChanges(&s, ch)
	RecordReviewChanges(&s, ch)
	if !slices.Equal(s.Run.ReviewChanged, []string{"src/api/auth.ts"}) {
		t.Fatalf("changed = %q", s.Run.ReviewChanged)
	}
	s.Run.ReviewDone = true
	RecordReviewChanges(&s, []FileChange{fedit(fe, "src/api/client.ts", "x")})
	if len(s.Run.ReviewChanged) != 1 {
		t.Fatalf("recorded after the review ended: %q", s.Run.ReviewChanged)
	}
}

// A rule the model returns empty or as a bare restriction word is not a
// rule: it is dropped before it is added, and the drop is counted in the
// result's diagnostic record. A real rule from the same result stays.
func TestExtractionDropsEmptyAndBareCueWordRules(t *testing.T) {
	home := isolate(t)
	dir := filepath.Join(home, "trace", "lms")
	cfg, _ := json.Marshal(lmstrace.Config{Enabled: true, Directory: dir})
	if err := os.WriteFile(filepath.Join(home, lmstrace.ConfigName), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	scope := sc("shape-guard")
	rev := mustQueue(t, scope.SessionID, "Fix the login page. Do not touch billing-api. Never ask for a password twice.")
	if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "fix the login page",
		NewConstraints: []string{"", "  ", "Do not.", "never", "Don’t", "ONLY", "do not touch billing-api"}}) {
		t.Fatal("not applied")
	}
	s, _ := Load(scope)
	if got := activeTexts(s); !slices.Equal(got, []string{"C-1 do not touch billing-api"}) {
		t.Fatalf("constraints = %q", got)
	}
	recs, _, err := trace.Read(filepath.Dir(dir), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Stage == goalResultStage && r.Outcome == "applied" {
			if n, _ := r.Detail["dropped_shapeless"].(float64); n != 6 {
				t.Fatalf("dropped = %v in %+v", r.Detail["dropped_shapeless"], r.Detail)
			}
			return
		}
	}
	t.Fatal("no applied record")
}

func TestShapelessIsAClosedList(t *testing.T) {
	for _, s := range []string{"", " ", "do not", "Don't!", "never.", "Only", "must not", "without", "avoid", "No", "“no”"} {
		if !shapeless(s) {
			t.Errorf("%q kept", s)
		}
	}
	for _, s := range []string{"do not touch billing-api", "no Redis", "avoid lodash", "not", "nothing"} {
		if shapeless(s) {
			t.Errorf("%q dropped", s)
		}
	}
}
