package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// Repeated inferred changes stay observations until the Model Judge responds.
func TestRepeatedStructuralGoalEvidenceDoesNotAsk(t *testing.T) {
	root, scope := driftSession(t, "remind-table", devconfig.LocalActionBlock)
	for _, path := range []string{"src/api/a.ts", "src/api/b.ts", "src/lib/a.ts"} {
		r, out := driftWrite(t, scope, root, path, path)
		if r.Handled || r.Notification != "" || out != "" {
			t.Fatalf("structural observation interrupted %s: %+v %q", path, r, out)
		}
		r.Settle(log.New(io.Discard, "", 0), true)
	}
	s, _ := constraints.Load(scope)
	if s.Drift.PendingQuestion != nil || len(s.Drift.Reminded) != 0 || len(s.Run.Flagged) != 0 || s.Interruptions.Total != 0 {
		t.Fatalf("structural observations recorded a decision: %+v %+v", s.Drift, s.Run)
	}
}

// Deny wins: a call a constraint denies is not also a reminder, so the
// drift signal reminds on the call that does run.
func TestConstraintDenyWithANewDriftSignalRecordsNoReminder(t *testing.T) {
	goalEnv(t, true)
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock}}); err != nil {
		t.Fatal(err)
	}
	root, _ := seedLocalChecks(t, "deny-wins")
	scope := testScope(t, "deny-wins", root)
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.Extracted.Goal = constraints.Goal{Text: "rework the login page", Source: constraints.SourceExtracted, Status: constraints.GoalActive,
			Revision: 1, AreaPaths: []string{"example-fe/**"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r, out := driftWrite(t, scope, root, "example-backend/src/x.ts", "deny-wins")
	if !r.Handled || !strings.Contains(out, "C-2") {
		t.Fatalf("the constraint break was let through: %s", out)
	}
	if strings.Contains(out, "ack drift") {
		t.Fatalf("a first drift signal asked alongside the constraint: %s", out)
	}
	s, _ := constraints.Load(scope)
	if s.Drift.Reminded != nil || s.Run.Flagged != nil || s.Drift.PendingQuestion != nil {
		t.Fatalf("a denied call recorded drift: %+v run %+v", s.Drift, s.Run)
	}
}

// A judged break denies like a constraint: the new drift signal of the
// same call is neither asked nor reminded.
func TestJudgedDenyWithANewDriftSignalRecordsNoReminder(t *testing.T) {
	root, scope := driftSession(t, "judged-wins", devconfig.LocalActionBlock)
	s, _ := constraints.Load(scope)
	x := testDecision(t, s, root, "src/api/Button.tsx", "judged-wins")
	x.judged = true
	x.elig = constraints.Eligibility{Verdict: constraints.VerdictEnforce}
	x.jf = constraints.Finding{ConstraintUID: constraints.ReuseUID, DisplayID: constraints.ReuseDisplayID, Kind: constraints.KindJudged,
		Result: constraints.ResultViolation, Path: filepath.Join(root, "src/api/Button.tsx"), Match: "Reuse the existing Button component?"}
	st := s
	if err := x.decide(&st); err != nil {
		t.Fatal(err)
	}
	if !x.deny || !x.jdeny || x.driftDeny || x.reminded {
		t.Fatalf("decision = deny %t judged %t drift %t reminded %t", x.deny, x.jdeny, x.driftDeny, x.reminded)
	}
	if st.Drift.Reminded != nil || st.Run.Flagged != nil || st.Drift.PendingQuestion != nil || st.Judged == nil || st.Judged.Pending == nil {
		t.Fatalf("state after a judged deny: drift %+v run %+v judged %+v", st.Drift, st.Run, st.Judged)
	}
}

func TestParallelGateCallsDoNotPromoteStructuralEvidence(t *testing.T) {
	root, scope := driftSession(t, "remind-race-gate", devconfig.LocalActionBlock)
	var wg sync.WaitGroup
	results := make([]LocalGateResult, 2)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "src/api", string(rune('a'+i))+".ts"), "content": "x"})
			results[i] = LocalGate(context.Background(), io.Discard, log.New(io.Discard, "", 0), denyContract{}, scope, root, "Write", in, "race-gate-"+string(rune('a'+i)))
		}()
	}
	wg.Wait()
	for _, r := range results {
		if r.Handled || r.Notification != "" {
			t.Fatalf("parallel structural observation interrupted: %+v", r)
		}
	}
	s, _ := constraints.Load(scope)
	if len(s.Run.Flagged) != 0 || s.Drift.PendingQuestion != nil {
		t.Fatalf("parallel structural changes recorded a verdict: flagged %+v, question %+v", s.Run.Flagged, s.Drift.PendingQuestion)
	}
}

// A change drift could not read is a silent note through the gate: it never
// reminds or asks, and the end-of-run review still names it.
func TestUncheckableChangeIsSilentThroughTheGate(t *testing.T) {
	root, scope := driftSession(t, "remind-unchecked", devconfig.LocalActionBlock)
	in := json.RawMessage(`{"command":"echo hello > $OUT"}`)
	for _, id := range []string{"unchecked-1", "unchecked-2"} {
		var out bytes.Buffer
		r := LocalGate(context.Background(), &out, log.New(io.Discard, "", 0), denyContract{}, scope, root, "Bash", in, id)
		if r.Handled || r.Notification != "" || out.Len() != 0 {
			t.Fatalf("%s: an uncheckable change interrupted: %+v %s", id, r, out.String())
		}
		r.Settle(log.New(io.Discard, "", 0), true)
	}
	s, _ := constraints.Load(scope)
	if !slices.ContainsFunc(s.Run.Flagged, func(f constraints.FlaggedChange) bool {
		return f.Kind == constraints.SignalUnavailable && strings.Contains(f.Reason, "could not tell which files")
	}) {
		t.Fatalf("the review does not name the uncheckable change: %+v", s.Run.Flagged)
	}
}

func TestStructuralGoalEvidenceDescribesTheObservedChanges(t *testing.T) {
	root, scope := driftSession(t, "structural-evidence", devconfig.LocalActionBlock)
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "package.json"), "content": "{}"})
	s, _ := constraints.Load(scope)
	evidence := structuralGoalEvidence(scope.Provider, s, constraints.Normalise("Write", in, root, nil))
	for _, want := range []string{"package.json is outside the area", "package.json changes a dependency manifest"} {
		if !strings.Contains(evidence, want) {
			t.Errorf("model evidence lacks %q: %q", want, evidence)
		}
	}
}

func TestStructuralObservationIsNotTracedAsAReminder(t *testing.T) {
	root, scope := driftSession(t, "remind-trace", devconfig.LocalActionBlock)
	read := timelineTrace(t)
	r, _ := driftWrite(t, scope, root, "src/api/a.ts", "remind-trace")
	if r.Handled || r.Notification != "" {
		t.Fatalf("the structural observation interrupted the call: %+v", r)
	}
	r.Settle(log.New(io.Discard, "", 0), true)
	for _, record := range read() {
		if record.Stage == "lms.drift.reminded" {
			t.Fatalf("the structural observation was traced as a reminder: %+v", record)
		}
	}
}

func TestModelReminderWaitsForAnAnswerThatCarriesIt(t *testing.T) {
	root, scope := goalJudgeSession(t, "remind-dropped")
	a := goalJudgeAgent{contract: denyContract{}}
	if stopped, out, _ := goalJudgeCall(t, a, scope, root, "src/api/a.ts", "x", "changed"); stopped {
		t.Fatalf("the original change unexpectedly stopped: %s", out)
	}
	logger := log.New(io.Discard, "", 0)
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, "src/login/page.ts"), "content": "x"})
	r := PerCallGate(t.Context(), io.Discard, logger, PerCallInput{Contract: a.contract, Scope: scope, Cwd: root,
		Tool: "Write", Input: in, ToolUseID: "blocked", AlignmentPolicy: devconfig.LocalActionBlock})
	if r.Handled || !strings.Contains(r.Notification, "src/api/a.ts") {
		t.Fatalf("the model finding was not staged for delivery: %+v", r)
	}
	r.SettleResponse(logger, ApplyResult{Refused: true, Decision: DecisionDeny, WriteState: "complete"}, "")
	s, _ := constraints.Load(scope)
	if len(s.Drift.Reminded) != 0 || len(s.Run.Flagged) != 0 || len(constraints.UndeliveredPostJudgements(s)) != 1 {
		t.Fatalf("the unwritten reminder was treated as delivered: %+v %+v", s.Drift, s.Run)
	}
	if stopped, out, note := goalJudgeCall(t, a, scope, root, "src/login/page.ts", "x", "retry"); stopped ||
		!strings.Contains(note, "src/api/a.ts") {
		t.Fatalf("the retry did not carry the pending model reminder: %q %q", out, note)
	}
	s, _ = constraints.Load(scope)
	if len(s.Drift.Reminded) != 1 || s.Drift.Reminded[0].Pending != "" || len(s.Run.Flagged) != 1 {
		t.Fatalf("the delivered reminder was not recorded: %+v %+v", s.Drift, s.Run)
	}
}

// Notify mode and a judged break the developer let through flag the call;
// those flags too stay only if the call goes on.
func TestNotifyFlagIsDroppedWhenTheCallDoesNotGoOn(t *testing.T) {
	root, scope := fileBudgetSession(t, "notify-dropped", devconfig.LocalActionNotify)
	r, _ := driftWrite(t, scope, root, "src/api/a.ts", "nd-1")
	if r.Handled || r.Notification == "" {
		t.Fatalf("notify = %+v", r)
	}
	r.Settle(log.New(io.Discard, "", 0), false)
	if s, _ := constraints.Load(scope); s.Run.Flagged != nil {
		t.Fatalf("a call that did not go on was flagged: %+v", s.Run.Flagged)
	}
}

// AnswerCarries is what the adapters settle with: the call goes on, and an
// answer that had something to tell the agent was written with it.
func TestAnswerCarries(t *testing.T) {
	for _, tc := range []struct {
		res  ApplyResult
		note string
		want bool
	}{
		{ApplyResult{Emitted: true, WriteState: "complete"}, "reminder", true},
		{ApplyResult{WriteState: "empty"}, "reminder", false},
		{ApplyResult{WriteState: "empty"}, "", true},
		{ApplyResult{Emitted: true, WriteState: "partial"}, "reminder", false},
		{ApplyResult{Refused: true, WriteState: "failed"}, "", false},
		{ApplyResult{Decision: DecisionDeny, Emitted: true}, "reminder", false},
		{ApplyResult{Decision: DecisionAsk, Emitted: true}, "", false},
	} {
		if got := AnswerCarries(tc.res, tc.note); got != tc.want {
			t.Errorf("AnswerCarries(%+v, %q) = %v, want %v", tc.res, tc.note, got, tc.want)
		}
	}
}

// testDecision is the gate's decision for a Write of root/rel, built
// against snapshot the way the gate builds it before taking the lock.
func testDecision(t *testing.T, snapshot constraints.State, root, rel, toolUseID string) *localDecision {
	t.Helper()
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, filepath.FromSlash(rel)), "content": "x"})
	changes := constraints.Normalise("Write", in, root, nil)
	return &localDecision{snapshot: snapshot, changes: changes, key: constraints.ActionKey("Write", changes),
		attempt: constraints.NewAttempt("Write", in, "", toolUseID), toolUseID: toolUseID}
}
