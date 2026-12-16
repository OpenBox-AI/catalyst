package constraints

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// pinClock fixes nowFn for the test.
func pinClock(t *testing.T, at time.Time) {
	t.Helper()
	prev := nowFn
	nowFn = func() time.Time { return at }
	t.Cleanup(func() { nowFn = prev })
}

// A goal the developer sets is one more statement of intent: it is sent as
// the current goal with the next prompt, and that prompt can replace it.
func TestGoalFollowsTheLatestIntent(t *testing.T) {
	isolate(t)
	at := time.Date(2026, 11, 12, 3, 0, 0, 0, time.UTC)
	pinClock(t, at)
	scope := sc("latest-intent")
	rev := mustQueue(t, scope.SessionID, "rework the login page")
	if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "rework the login page", AreaPaths: []string{"src/login/**"}}) {
		t.Fatal("first prompt not applied")
	}
	s, _ := Load(scope)
	if g := s.EffectiveGoal(); g.Text != "rework the login page" || g.Source != SourceExtracted || !g.UpdatedAt.Equal(at) {
		t.Fatalf("prompt 1 goal = %+v", g)
	}

	edited := at.Add(time.Minute)
	pinClock(t, edited)
	if _, err := Update(scope, func(s *State) error { SetGoal(s, "rework the login and signup pages"); return nil }); err != nil {
		t.Fatal(err)
	}
	s, _ = Load(scope)
	g := s.EffectiveGoal()
	if g.Text != "rework the login and signup pages" || g.Source != SourceCLI || g.Status != GoalActive || g.AreaPaths != nil ||
		g.Revision != 2 || !g.UpdatedAt.Equal(edited) || s.Accepted.Goal.Text != "" {
		t.Fatalf("goal set = %+v (accepted %+v)", g, s.Accepted.Goal)
	}

	rev = mustQueue(t, scope.SessionID, "actually, write the release notes instead")
	x := &fakeExtractor{fn: func(_ string, p lms.ExtractPayload) (lms.ExtractResult, error) {
		if p.CurrentGoal == nil || p.CurrentGoal.Text != "rework the login and signup pages" {
			t.Errorf("the edited goal was not sent as the current goal: %+v", p.CurrentGoal)
		}
		if p.AcceptedMemory != nil && p.AcceptedMemory.Text != "" {
			t.Errorf("the goal was also sent as developer memory: %+v", p.AcceptedMemory)
		}
		return lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "write the release notes"}, nil
	}}
	pinClock(t, edited.Add(time.Minute))
	if err := RunExtraction(context.Background(), x, scope, rev); err != nil {
		t.Fatal(err)
	}
	s, _ = Load(scope)
	if g := s.EffectiveGoal(); g.Text != "write the release notes" || g.Source != SourceExtracted || g.Revision != 3 ||
		!g.UpdatedAt.Equal(edited.Add(time.Minute)) {
		t.Fatalf("prompt 2 did not replace the edited goal: %+v", g)
	}
}

// A goal the developer sets while an earlier prompt is still being read
// stays: that prompt was written before the edit. Its constraints still land.
func TestGoalSetWhileAnEarlierPromptIsReadKeepsTheEdit(t *testing.T) {
	isolate(t)
	scope := sc("edit-in-flight")
	rev := mustQueue(t, scope.SessionID, "rework the login page; do not touch billing")
	x := &fakeExtractor{fn: func(string, lms.ExtractPayload) (lms.ExtractResult, error) {
		if _, err := Update(scope, func(s *State) error { SetGoal(s, "rework the signup page"); return nil }); err != nil {
			return lms.ExtractResult{}, err
		}
		return lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "rework the login page", NewConstraints: []string{"do not touch billing"}}, nil
	}}
	if err := RunExtraction(context.Background(), x, scope, rev); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(scope)
	if g := s.EffectiveGoal(); g.Text != "rework the signup page" || g.Source != SourceCLI {
		t.Fatalf("an earlier prompt overwrote the developer's edit: %+v", g)
	}
	if act := active(s); len(act) != 1 || act[0].Text != "do not touch billing" {
		t.Fatalf("the earlier prompt's constraints were lost: %+v", act)
	}
}

// Releasing the goal leaves the session without one until a later prompt
// states a task; rule-only updates and completion do not bring it back.
func TestReleasedGoalWaitsForAPromptThatStatesATask(t *testing.T) {
	var s State
	if err := ReleaseGoal(&s); err == nil {
		t.Fatal("released a goal that does not exist")
	}
	SetGoal(&s, "rework the login page")
	if err := ReleaseGoal(&s); err != nil {
		t.Fatal(err)
	}
	g := s.EffectiveGoal()
	if g.Text != "" || g.Status != GoalReleased || g.Source != SourceCLI || g.Revision != 2 {
		t.Fatalf("released goal = %+v", g)
	}
	if DriftActive(s, DriftConfig{}) {
		t.Fatal("drift still runs against a released goal")
	}
	if out := Render(s); out == "" || !strings.Contains(out, "released") {
		t.Fatalf("render does not say the goal was released: %q", out)
	}
	if err := ReleaseGoal(&s); err == nil {
		t.Fatal("released the goal twice")
	}
	if p := s.Extracted.modelContext(); p != nil && p.Text != "" {
		t.Fatalf("the released goal is still sent as the current goal: %+v", p)
	}

	applyOp(&s, lms.ExtractResult{Op: lms.GoalRefine, NewConstraints: []string{"keep the tests green"}, AreaPaths: []string{"src/**"}})
	applyOp(&s, lms.ExtractResult{Op: lms.GoalComplete})
	applyOp(&s, lms.ExtractResult{Op: lms.GoalReplace})
	if g := s.EffectiveGoal(); g.Status != GoalReleased || g.Text != "" || g.AreaPaths != nil || len(active(s)) != 1 {
		t.Fatalf("a prompt that states no task brought the goal back: %+v %+v", g, active(s))
	}

	applyOp(&s, lms.ExtractResult{Op: lms.GoalRefine, Goal: "write the release notes"})
	if g := s.EffectiveGoal(); g.Status != GoalActive || g.Text != "write the release notes" || g.Source != SourceExtracted {
		t.Fatalf("a prompt that states a task did not set the goal: %+v", g)
	}
	if !DriftActive(s, DriftConfig{}) {
		t.Fatal("drift did not resume with the new goal")
	}
}

// A question an older version asked about a goal change (goal_changed,
// answered with a confirm that no longer exists) is dropped on load, so it no
// longer waits on the developer or holds back the end-of-run review. A drift
// question about anything else stays open.
func TestLegacyGoalChangedQuestionIsDroppedOnLoad(t *testing.T) {
	isolate(t)
	ws, _ := driftRepo(t)
	scope := scopeIn(ws, "legacy-goal-changed")
	fixture, err := os.ReadFile(filepath.Join("testdata", "state", "goal-changed-question-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := sessionstate.StoreFor(scope.Provider)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Update(context.Background(), scope, func(json.RawMessage, string) (json.RawMessage, error) { return fixture, nil }); err != nil {
		t.Fatal(err)
	}
	s, err := Load(scope)
	if err != nil || s.Recovery != nil {
		t.Fatalf("load: %v %+v", err, s.Recovery)
	}
	if s.Drift.PendingQuestion != nil || s.DriftQuestionInRun() {
		t.Fatalf("the goal_changed question survived the load: %+v", s.Drift.PendingQuestion)
	}
	if s.EffectiveGoal().Text != "write the release notes" {
		t.Fatalf("goal = %+v", s.EffectiveGoal())
	}

	var other State
	if err := json.Unmarshal([]byte(`{"drift":{"pending_question":{"result":{"active":true,"signals":[{"kind":"outside_area","path":"src/api/a.ts","dir":"src/api"}]},"question":"q","at":"2026-11-10T09:05:00Z"}}}`), &other); err != nil {
		t.Fatal(err)
	}
	if other.Drift.PendingQuestion == nil {
		t.Fatal("a drift question about another signal was dropped")
	}
}

// Session files written while goals could be accepted keep working: the
// accepted goal becomes the session goal (text, source, revision), the
// revision counter never moves back, and the old replaced-goal marker is
// read and dropped, so the session no longer asks about it.
func TestLegacyAcceptedGoalMovesIntoTheSessionGoalOnLoad(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	scope := scopeIn(ws, "legacy-accepted")
	fixture, err := os.ReadFile(filepath.Join("testdata", "state", "accepted-goal-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := sessionstate.StoreFor(scope.Provider)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Update(context.Background(), scope, func(json.RawMessage, string) (json.RawMessage, error) { return fixture, nil }); err != nil {
		t.Fatal(err)
	}
	s, err := Load(scope)
	if err != nil || s.Recovery != nil {
		t.Fatalf("load: %v %+v", err, s.Recovery)
	}
	g := s.EffectiveGoal()
	if g.Text != "rework the login page" || g.Source != SourceCLI || g.Status != GoalActive || g.Revision != 3 ||
		len(g.AreaPaths) != 1 || s.Extracted.Goal.Text != g.Text || s.Accepted.Goal.Text != "" {
		t.Fatalf("migrated goal = %+v (accepted %+v)", g, s.Accepted.Goal)
	}
	if s.MemoryRevision() != 5 {
		t.Fatalf("revision counter moved back: %d", s.MemoryRevision())
	}
	if len(s.Accepted.Constraints) != 1 || s.Accepted.Constraints[0].ID != "C-2" || len(s.Extracted.Constraints) != 1 {
		t.Fatalf("constraints changed authority: %+v / %+v", s.Accepted.Constraints, s.Extracted.Constraints)
	}
	if c := AddConstraint(&s, "more", SourceExtracted); c.ID != "C-3" {
		t.Fatalf("reused an id: %+v", c)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "previous_goal") {
		t.Fatalf("the replaced-goal marker survived: %s", b)
	}
	inArea := filepath.Join(fe, "src", "login", "x.tsx")
	change := FileChange{Path: inArea, CanonicalPath: inArea, Op: OpEdit, Added: []string{"x"}, Coverage: CoverageFull}
	s.Extracted.Goal.AreaPaths = []string{"example-fe/src/login/**"}
	if r := EvaluateDrift(s, []FileChange{change}, DriftConfig{}); r.Asks() {
		t.Fatalf("a migrated session still asks: %+v", r.Signals)
	}

	var old State
	if err := json.Unmarshal([]byte(`{"goal":{"text":"manual","source":"cli","revision":5}}`), &old); err != nil {
		t.Fatal(err)
	}
	if g := old.EffectiveGoal(); g.Text != "manual" || g.Source != SourceCLI || g.Revision != 5 || old.Accepted.Goal.Text != "" {
		t.Fatalf("single-goal file: %+v", old)
	}
}

// A prompt that moves the session to another task is followed, not asked
// about: drift measures the new goal and its questions never ask the
// developer to confirm a goal.
func TestAPromptThatReplacesTheGoalDoesNotAsk(t *testing.T) {
	ws, fe := driftRepo(t)
	s := activeGoal(ws)
	s.Extracted.Goal.Text = "Rework the login page"
	applyOp(&s, lms.ExtractResult{Revision: 2, Op: lms.GoalReplace, Goal: "Refactor the auth client", AreaPaths: []string{"example-fe/src/api/**"}})
	if r := EvaluateDrift(s, []FileChange{fedit(fe, "src/api/auth.ts", "x")}, DriftConfig{}); r.Asks() {
		t.Fatalf("a replaced goal asked: %+v", r.Signals)
	}
	r := EvaluateDrift(s, []FileChange{fedit(fe, "src/components/pages/login/x.tsx", "x")}, DriftConfig{})
	if len(r.Signals) != 1 || r.Signals[0].Kind != SignalOutsideArea {
		t.Fatalf("drift is not measured against the new goal: %+v", r.Signals)
	}
	if q := DriftQuestion(context.Background(), nil, s, r); strings.Contains(q, "confirm") || !strings.Contains(q, "src/components/pages/login/x.tsx") {
		t.Fatalf("question = %q", q)
	}
	// The question names the file; the goal it is measured against reaches the
	// developer in the explanation that follows it.
	if e := DriftExplanation(s, r, nil); !strings.Contains(e, "Original goal (recorded): Refactor the auth client") {
		t.Fatalf("explanation = %q", e)
	}
}

// The re-told block names who stated the goal instead of an authority mark.
func TestRenderLabelsTheGoalBySource(t *testing.T) {
	var s State
	applyOp(&s, lms.ExtractResult{Op: lms.GoalReplace, Goal: "rework the login page"})
	if out := Render(s); !strings.HasPrefix(out, `OpenBox session goal (rev 1): "rework the login page" (from your prompts)`) {
		t.Fatalf("render = %q", out)
	}
	SetGoal(&s, "rework the signup page")
	out := Render(s)
	if !strings.HasPrefix(out, `OpenBox session goal (rev 2): "rework the signup page" (set by you)`) {
		t.Fatalf("render = %q", out)
	}
	for _, old := range []string{"[accepted]", "[extracted]"} {
		if strings.Contains(out, old) {
			t.Fatalf("render keeps %s: %q", old, out)
		}
	}
	SetGoal(&s, "pretend (set by you)")
	if out := Render(s); strings.Contains(out, `you)" (set`) || !strings.Contains(out, `"pretend set by you" (set by you)`) {
		t.Fatalf("a typed label was kept in the goal's own words: %q", out)
	}
}

// timelineTrace points the local trace every process writes (always on) at
// a scratch directory with content capture as given, and returns a reader
// of the records written there. The opt-in model journal stays off.
func timelineTrace(t *testing.T, content bool) func() []trace.Record {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	trace.SetContentCapture(func() bool { return content })
	t.Cleanup(func() { trace.SetContentCapture(nil) })
	return func() []trace.Record {
		recs, _, err := trace.Read(dir, nil)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return recs
	}
}

func goalRows(recs []trace.Record) []trace.Record {
	var out []trace.Record
	for _, r := range recs {
		if r.Stage == "lms.goal.apply" {
			out = append(out, r)
		}
	}
	return out
}

// A goal change is on the session's timeline without the opt-in model
// journal: its op, the goal the session now has and, in the detail, the
// prompt it came from.
func TestGoalChangeIsOnTheTimelineByDefault(t *testing.T) {
	home := isolate(t)
	read := timelineTrace(t, true)
	scope := sc("traced-goal")
	rev := mustQueue(t, scope.SessionID, "please rework the login page")
	if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: `rework the "login" page`}) {
		t.Fatal("not applied")
	}
	rows := goalRows(read())
	if len(rows) != 1 || rows[0].Outcome != "applied" || rows[0].SessionID != scope.SessionID {
		t.Fatalf("goal rows = %+v", rows)
	}
	if want := `revision=1 op=replace current_revision goal="rework the \"login\" page"`; rows[0].Summary != want {
		t.Fatalf("summary = %q, want %q", rows[0].Summary, want)
	}
	if d := rows[0].Detail; d["prompt"] != "please rework the login page" || d["goal"] != `rework the "login" page` || d["op"] != "replace" {
		t.Fatalf("detail = %+v", d)
	}
	if _, err := os.Stat(filepath.Join(home, "trace", "lms")); !os.IsNotExist(err) {
		t.Fatalf("the opt-in journal was written: %v", err)
	}
}

// With content capture off the row says that the goal changed and how, but
// neither the goal nor the prompt: both are kept by their size only.
func TestGoalChangeWithoutContentCaptureCarriesNoText(t *testing.T) {
	isolate(t)
	read := timelineTrace(t, false)
	scope := sc("traced-goal-private")
	rev := mustQueue(t, scope.SessionID, "please rework the login page")
	if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "rework the login page"}) {
		t.Fatal("not applied")
	}
	rows := goalRows(read())
	if len(rows) != 1 || rows[0].Summary != "revision=1 op=replace current_revision" {
		t.Fatalf("goal rows = %+v", rows)
	}
	for _, key := range []string{"prompt", "goal"} {
		if m, ok := rows[0].Detail[key].(map[string]any); !ok || m["omitted"] != true {
			t.Fatalf("%s = %#v, want it kept by size only", key, rows[0].Detail[key])
		}
	}
}

// Only a change to the goal's text or area is a goal row: a refine that
// only adds a constraint, or a replace that restates the same goal, is not.
func TestOnlyAGoalTextOrAreaChangeIsAGoalRow(t *testing.T) {
	isolate(t)
	read := timelineTrace(t, true)
	scope := sc("goal-rows")
	steps := []struct {
		res  lms.ExtractResult
		rows int
	}{
		{lms.ExtractResult{Op: lms.GoalReplace, Goal: "rework the login page", AreaPaths: []string{"src/login/**"}}, 1},
		{lms.ExtractResult{Op: lms.GoalRefine, NewConstraints: []string{"do not touch billing"}}, 1},
		{lms.ExtractResult{Op: lms.GoalReplace, Goal: "rework the login page", AreaPaths: []string{"src/login/**"}, NewConstraints: []string{"keep the tests green"}}, 1},
		{lms.ExtractResult{Op: lms.GoalRefine, AreaPaths: []string{"src/api/**"}}, 2},
	}
	for i, st := range steps {
		rev := mustQueue(t, scope.SessionID, "do not touch billing; keep the tests green")
		st.res.Revision = rev
		if !ApplyExtraction(scope, rev, st.res) {
			t.Fatalf("step %d not applied", i)
		}
		if n := len(goalRows(read())); n != st.rows {
			t.Fatalf("step %d: %d goal rows, want %d", i, n, st.rows)
		}
	}
}

// The goal a row carries is cut before it is quoted, so the quoted goal
// stays within its bound however much escaping it needs, and still reads
// back as one string.
func TestGoalRowKeepsTheQuotedGoalWithinItsBound(t *testing.T) {
	isolate(t)
	read := timelineTrace(t, true)
	scope := sc("goal-row-bound")
	goal := strings.Repeat(`<a href="x">&</a> `, 30)
	rev := mustQueue(t, scope.SessionID, "fix the links")
	if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: goal}) {
		t.Fatal("not applied")
	}
	rows := goalRows(read())
	if len(rows) != 1 {
		t.Fatalf("goal rows = %+v", rows)
	}
	_, quoted, ok := strings.Cut(rows[0].Summary, " goal=")
	if !ok || len(quoted) > maxSummaryGoalBytes {
		t.Fatalf("quoted goal is %d bytes (bound %d): %q", len(quoted), maxSummaryGoalBytes, rows[0].Summary)
	}
	var back string
	if err := json.Unmarshal([]byte(quoted), &back); err != nil || back == "" || !strings.HasPrefix(cleanText(goal, MaxGoalRunes), back) {
		t.Fatalf("quoted goal does not read back: %v %q", err, back)
	}
}

// A goal completed by a prompt adds no constraints, also when the developer
// set the goal while that prompt was read and only its constraint changes
// would otherwise apply.
func TestCompletionAddsNoConstraintsWhenTheDeveloperGoalIsKept(t *testing.T) {
	isolate(t)
	scope := sc("complete-kept")
	rev := mustQueue(t, scope.SessionID, "that's done; do not touch billing")
	x := &fakeExtractor{fn: func(string, lms.ExtractPayload) (lms.ExtractResult, error) {
		if _, err := Update(scope, func(s *State) error { SetGoal(s, "rework the signup page"); return nil }); err != nil {
			return lms.ExtractResult{}, err
		}
		return lms.ExtractResult{Revision: rev, Op: lms.GoalComplete, NewConstraints: []string{"do not touch billing"}}, nil
	}}
	if err := RunExtraction(context.Background(), x, scope, rev); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(scope)
	if g := s.EffectiveGoal(); g.Text != "rework the signup page" || g.Status != GoalActive {
		t.Fatalf("goal = %+v", g)
	}
	if act := active(s); len(act) != 0 {
		t.Fatalf("a completion added constraints: %+v", act)
	}
}
