package constraints

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// driftAttempt runs one mutating call through drift the way the local gate
// does, under Update: decide, count and store the question on an ask,
// commit on a pass. It reports whether the call was asked.
func driftAttempt(t *testing.T, sid string, ch []FileChange) bool {
	t.Helper()
	key := ActionKey("Edit", ch)
	asked := false
	if _, err := Update(sc(sid), func(s *State) error {
		r := DecideDrift(*s, ch, DriftConfig{}, key, Attempt{Fingerprint: key})
		asked = r.Asks()
		if asked {
			CountInterruption(s, CauseDrift)
		}
		CommitDrift(s, r, asked, DriftReason(r, s.EffectiveGoal().AreaPaths), time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return asked
}

func ackDrift(t *testing.T, sid, form, reason string) string {
	t.Helper()
	var line string
	if _, err := Update(sc(sid), func(s *State) error {
		if s.Drift.PendingQuestion == nil {
			t.Fatal("no pending drift question")
		}
		line = driftAck(t, s, form, reason, s.Drift.PendingQuestion.Result)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return line
}

// A once answer covers that exact call for the rest of the session, and
// no other call.
func TestDriftConfirm_OnceHoldsForTheExactCall(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "confirm-once"
	goalState(t, sid, ws, loginArea)
	api := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
	if !driftAttempt(t, sid, api) {
		t.Fatal("the outside edit was not asked")
	}
	if line := ackDrift(t, sid, DriftAckOnce, "just this once"); !strings.Contains(line, "exact call") {
		t.Errorf("ack line = %q", line)
	}
	s, _ := Load(sc(sid))
	other := []FileChange{fedit(fe, "src/api/client.ts", "y")}
	r := EvaluateDrift(s, other, DriftConfig{})
	if Confirmed(s, r, ActionKey("Edit", other)) {
		t.Fatal("a once confirmation covered a different action")
	}
	for i := 0; i < 2; i++ {
		if driftAttempt(t, sid, api) {
			t.Fatalf("retry %d of the confirmed call was asked", i+1)
		}
	}
	s, _ = Load(sc(sid))
	if len(s.Drift.Confirmations) != 1 {
		t.Fatalf("the once confirmation was not kept: %+v", s.Drift.Confirmations)
	}
}

// A fresh identical call is the same call: it is not asked again.
func TestDriftConfirm_OnceReusedByIdenticalFreshCall(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "confirm-once-fresh"
	goalState(t, sid, ws, loginArea)
	api := []FileChange{fedit(fe, "src/api/auth.ts", "x")}
	driftAttempt(t, sid, api)
	ackDrift(t, sid, DriftAckOnce, "one off")
	if driftAttempt(t, sid, api) {
		t.Fatal("the retry was asked")
	}
	if driftAttempt(t, sid, api) {
		t.Fatal("a fresh identical call was asked again")
	}
}

func TestDriftConfirm_ExceptionCoversSignalForGoalRevision(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "confirm-exception"
	goalState(t, sid, ws, loginArea)
	if !driftAttempt(t, sid, []FileChange{fedit(fe, "src/api/auth.ts", "x")}) {
		t.Fatal("not asked")
	}
	ackDrift(t, sid, DriftAckException, "the auth client needs the new token field")
	for _, rel := range []string{"src/api/auth.ts", "src/api/client.ts", "src/api/v2/token.ts"} {
		if driftAttempt(t, sid, []FileChange{fedit(fe, rel, "x")}) {
			t.Errorf("%s under the confirmed directory was asked", rel)
		}
	}
	if !driftAttempt(t, sid, []FileChange{fedit(fe, "src/lib/util.ts", "x")}) {
		t.Error("another directory was covered by the exception")
	}
	if _, err := Update(sc(sid), func(s *State) error {
		SetGoal(s, "something else")
		s.Extracted.Goal.AreaPaths = []string{loginArea}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !driftAttempt(t, sid, []FileChange{fedit(fe, "src/api/client.ts", "x")}) {
		t.Error("the exception outlived its goal revision")
	}
}

func TestDriftConfirm_ExceptionExpiresOnReplace(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "confirm-replace"
	goalState(t, sid, ws, loginArea)
	driftAttempt(t, sid, []FileChange{fedit(fe, "src/api/auth.ts", "x")})
	ackDrift(t, sid, DriftAckException, "ok")
	if !applyOpResult(t, sid, lms.GoalReplace, "rework the signup page", "example-fe/src/components/pages/signup/**") {
		t.Fatal("replace not applied")
	}
	if s, _ := Load(sc(sid)); s.Drift.Confirmations != nil {
		t.Fatalf("confirmations survived replace: %+v", s.Drift.Confirmations)
	}
	if !driftAttempt(t, sid, []FileChange{fedit(fe, "src/api/auth.ts", "x")}) {
		t.Fatal("the exception still applied after replace")
	}
}

func TestDriftConfirm_DependencyTaskAsksOnce(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "confirm-deps"
	goalState(t, sid, ws, "example-fe/**")
	asks := 0
	for i, name := range []string{"package.json", "package-lock.json", "pnpm-lock.yaml"} {
		if driftAttempt(t, sid, []FileChange{fedit(fe, name, "{}")}) {
			asks++
			if i == 0 {
				ackDrift(t, sid, DriftAckException, "adding the date library")
			}
		}
	}
	s, _ := Load(sc(sid))
	if asks != 1 || s.Interruptions.ByCause[CauseDrift] != 1 || s.Interruptions.Total != 1 {
		t.Fatalf("asks %d, interruptions %+v; want exactly one", asks, s.Interruptions)
	}
}

func TestDriftConfirm_TaskStartsSegment(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "confirm-task"
	goalState(t, sid, ws, loginArea)
	driftAttempt(t, sid, []FileChange{fedit(fe, "src/components/pages/login/x.tsx", "y")})
	driftAttempt(t, sid, []FileChange{fedit(fe, "src/api/auth.ts", "x")})
	before, _ := Load(sc(sid))
	if len(before.Drift.FilesInSegment) != 1 {
		t.Fatalf("segment files before = %v", before.Drift.FilesInSegment)
	}
	line := ackDrift(t, sid, DriftAckTask, "include example-fe/src/api/ in this task")
	s, _ := Load(sc(sid))
	if s.Drift.Segment != before.Drift.Segment+1 || s.Drift.FilesInSegment != nil || s.EffectiveGoal().Revision != before.EffectiveGoal().Revision+1 ||
		!strings.Contains(s.EffectiveGoal().Text, "include example-fe/src/api/ in this task") || s.Drift.GoalOp != lms.GoalRefine {
		t.Fatalf("task: %+v goal %+v", s.Drift, s.EffectiveGoal())
	}
	if !strings.Contains(line, "task scope updated") {
		t.Errorf("line = %q", line)
	}
	if driftAttempt(t, sid, []FileChange{fedit(fe, "src/api/auth.ts", "x")}) {
		t.Error("the task's own signal was asked again in its segment")
	}
}

// A task answer in the developer's own words, with no scope clause, is one
// more statement of intent: it becomes the session goal as a goal the
// developer set, and its signals are confirmed for the new segment.
func TestDriftConfirm_TaskInPlainWordsBecomesTheGoal(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "confirm-task-words"
	goalState(t, sid, ws, loginArea)
	driftAttempt(t, sid, []FileChange{fedit(fe, "src/api/auth.ts", "x")})
	before, _ := Load(sc(sid))
	line := ackDrift(t, sid, DriftAckTask, "also update the auth API client")
	s, _ := Load(sc(sid))
	g := s.EffectiveGoal()
	if g.Text != "also update the auth API client" || g.Source != SourceCLI || g.Revision <= before.EffectiveGoal().Revision ||
		s.Drift.Segment != before.Drift.Segment+1 || len(PendingDriftQuestions(s)) != 0 {
		t.Fatalf("goal %+v drift %+v", g, s.Drift)
	}
	if !strings.Contains(line, "new task segment") {
		t.Errorf("line = %q", line)
	}
	if driftAttempt(t, sid, []FileChange{fedit(fe, "src/api/auth.ts", "x")}) {
		t.Error("the task's own signal was asked again in its segment")
	}
}

// A scope clause that cannot be verified inside the checkout is refused: it
// is never read as a plain direction, which would drop the goal's area and
// grant more than the clause asked for.
func TestDriftConfirm_TaskWithAnUnverifiablePathIsRefused(t *testing.T) {
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "confirm-task-escape"
	goalState(t, sid, ws, loginArea)
	driftAttempt(t, sid, []FileChange{fedit(fe, "src/api/auth.ts", "x")})
	before, _ := Load(sc(sid))
	line := ackDrift(t, sid, DriftAckTask, "include ../outside in this task")
	s, _ := Load(sc(sid))
	if !reflect.DeepEqual(s.EffectiveGoal(), before.EffectiveGoal()) || s.Drift.Segment != before.Drift.Segment {
		t.Fatalf("goal changed: %+v -> %+v", before.EffectiveGoal(), s.EffectiveGoal())
	}
	if strings.Contains(line, "task scope updated") || strings.Contains(line, "new task segment") {
		t.Errorf("line = %q", line)
	}
}

func TestDriftConfirm_WrongRecordsLabel(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "confirm-wrong"
	goalState(t, sid, ws, loginArea)
	driftAttempt(t, sid, []FileChange{fedit(fe, "src/api/auth.ts", "x")})
	line := ackDrift(t, sid, DriftAckWrong, "the API is part of the login work")
	s, _ := Load(sc(sid))
	if len(s.Drift.Labels) != 1 || s.Drift.Labels[0].Signals[0] != SignalOutsideArea || s.Drift.Labels[0].Reason != "the API is part of the login work" {
		t.Fatalf("labels = %+v", s.Drift.Labels)
	}
	if len(s.Drift.Confirmations) != 1 || s.Drift.Confirmations[0].Label != DriftAckWrong || s.Drift.Confirmations[0].Scope != ScopeException {
		t.Fatalf("confirmations = %+v", s.Drift.Confirmations)
	}
	if !strings.Contains(line, "marked wrong") || driftAttempt(t, sid, []FileChange{fedit(fe, "src/api/auth.ts", "x")}) {
		t.Errorf("wrong did not confirm at exception scope (line %q)", line)
	}
}

func TestDriftQuestion_FallbackWhenNoHelper(t *testing.T) {
	ws, _ := driftRepo(t)
	s := activeGoal(ws)
	s.Extracted.Goal.Text = strings.Repeat("g", 130)
	missing := &lms.Client{Selection: lms.Selection{Reason: "test provider unavailable"}}
	for _, tc := range []struct {
		name string
		r    DriftResult
		want string
	}{
		{
			name: "signals on files",
			r:    DriftResult{Signals: []DriftSignal{{Kind: SignalOutsideArea, Path: "src/api/auth.ts"}, {Kind: SignalDependencyManifest, Path: "package.json"}}},
			want: "Editing src/api/auth.ts is outside the area the goal covers. Editing package.json changes a dependency manifest.",
		},
		{
			// A change with no usable path: unavailable, and no signal names a file.
			name: "no usable path",
			r:    DriftResult{Unavailable: true, ReasonCode: ReasonUnsupportedMutation},
			want: "This change could not be checked against the goal: OpenBox could not tell which files it writes (a path built at run time, or a program that picks its own files).",
		},
		{
			name: "a signal on no file, said once",
			r:    DriftResult{Signals: []DriftSignal{{Kind: SignalFileCount}, {Kind: SignalFileCount}}},
			want: "This change takes this task past the number of files it usually changes.",
		},
	} {
		for client, cl := range map[string]*lms.Client{"nil client": nil, "no socket": missing} {
			got := DriftQuestion(context.Background(), cl, s, tc.r)
			if got != tc.want {
				t.Errorf("%s, %s: question = %q\nwant %q", tc.name, client, got, tc.want)
			}
			// No signal code and no goal quote.
			for _, leak := range []string{SignalOutsideArea, SignalDependencyManifest, SignalFileCount, ReasonUnsupportedMutation, "ggg", `"`} {
				if strings.Contains(got, leak) {
					t.Errorf("%s, %s: question %q carries %q", tc.name, client, got, leak)
				}
			}
		}
	}
}
