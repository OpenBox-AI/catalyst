package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

const testDesktopDriftID = "D-1234567890ABCDEF"
const testDesktopActionKey = "exact-desktop-action"

func seedDesktopDriftReview(t *testing.T, sid string) (constraints.Scope, string, int) {
	t.Helper()
	seedDemoSession(t, sid)
	scope := goalScopeOf(t, sid)
	revision := 0
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		revision = s.EffectiveGoal().Revision
		s.Drift.PendingQuestions = []constraints.DriftPending{{
			ID: testDesktopDriftID, Question: "Allow the desktop change?", At: time.Now().UTC(),
			Result: constraints.DriftResult{
				Active: true, GoalRevision: revision, Segment: s.Drift.Segment,
				DecisionRevision: s.Drift.DecisionRevision, ActionKey: testDesktopActionKey,
				Signals: []constraints.DriftSignal{{Kind: constraints.SignalOutsideArea, Path: "desktop/src/SessionGoal.tsx", Dir: "desktop/src"}},
			},
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r, err := resolveSession(sid, nil)
	if err != nil {
		t.Fatal(err)
	}
	return scope, r.token(), revision
}

func approveDesktopDrift(t *testing.T, answer func(io.Writer, string) error) {
	t.Helper()
	previous := confirmOutOfBand
	confirmOutOfBand = answer
	t.Cleanup(func() { confirmOutOfBand = previous })
}

func TestSessionDriftAllowOnceRequiresNativeConfirmationAndGrantsOneRetry(t *testing.T) {
	isolateHome(t)
	scope, ref, revision := seedDesktopDriftReview(t, "desktop-drift-allow")
	var reason string
	approveDesktopDrift(t, func(_ io.Writer, value string) error { reason = value; return nil })

	a, out, errb := testApp(nil)
	args := []string{"session", "drift", "allow-once", "--session-ref", ref, "--goal-revision", strconv.Itoa(revision), testDesktopDriftID}
	if code := a.run(args); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(reason, "Allow the desktop change?") || !strings.Contains(reason, "Goal: rework the OpenBox login page") || !strings.Contains(reason, "SessionGoal.tsx") || strings.Contains(reason, testDesktopDriftID) {
		t.Fatalf("confirmation reason = %q", reason)
	}
	if !strings.Contains(out.String(), "acknowledged for that exact call") {
		t.Fatalf("out = %q", out.String())
	}
	s, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	// The approval answers that exact call for the rest of the session.
	if !constraints.HasDriftOnce(s, testDesktopActionKey) || constraints.HasDriftOnce(s, testDesktopActionKey+"-other") {
		t.Fatal("desktop approval does not hold for exactly its own call")
	}
}

func TestSessionDriftAllowOnceRejectsChangedReviewAfterConfirmation(t *testing.T) {
	isolateHome(t)
	scope, ref, revision := seedDesktopDriftReview(t, "desktop-drift-stale")
	approveDesktopDrift(t, func(_ io.Writer, _ string) error {
		_, err := constraints.Update(scope, func(s *constraints.State) error {
			constraints.SetGoal(s, "A newer task")
			return nil
		})
		return err
	})

	a, _, errb := testApp(nil)
	code := a.run([]string{"session", "drift", "allow-once", "--session-ref", ref, "--goal-revision", strconv.Itoa(revision), testDesktopDriftID})
	if code == exitOK || !strings.Contains(errb.String(), "changed while you were confirming") {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	s, _ := constraints.Load(scope)
	if constraints.HasDriftOnce(s, testDesktopActionKey) {
		t.Fatal("stale confirmation granted the old action")
	}
}

func TestSessionDriftAllowOnceKeepsReviewOpenWhenConfirmationIsCancelled(t *testing.T) {
	isolateHome(t)
	scope, ref, revision := seedDesktopDriftReview(t, "desktop-drift-cancel")
	approveDesktopDrift(t, func(io.Writer, string) error { return errNotConfirmed })

	a, _, errb := testApp(nil)
	code := a.run([]string{"session", "drift", "allow-once", "--session-ref", ref, "--goal-revision", strconv.Itoa(revision), testDesktopDriftID})
	if code == exitOK || !strings.Contains(errb.String(), "nothing was changed") {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	s, _ := constraints.Load(scope)
	if constraints.HasDriftOnce(s, testDesktopActionKey) || len(constraints.PendingDriftQuestions(s)) != 1 {
		t.Fatal("cancelled confirmation changed the review")
	}
}

func TestSessionDriftAllowOnceFailsClosedWhenConfirmationIsUnavailable(t *testing.T) {
	isolateHome(t)
	scope, ref, revision := seedDesktopDriftReview(t, "desktop-drift-unavailable")
	approveDesktopDrift(t, func(io.Writer, string) error { return errNoOutOfBandConfirm })
	a, _, _ := testApp(nil)
	if code := a.run([]string{"session", "drift", "allow-once", "--session-ref", ref, "--goal-revision", strconv.Itoa(revision), testDesktopDriftID}); code == exitOK {
		t.Fatal("unavailable confirmation unexpectedly approved the action")
	}
	s, _ := constraints.Load(scope)
	if constraints.HasDriftOnce(s, testDesktopActionKey) || len(constraints.PendingDriftQuestions(s)) != 1 || len(s.Drift.Receipts) != 0 {
		t.Fatal("unavailable confirmation changed the review")
	}
}

func TestOutOfBandConfirmCapabilityBelongsToThePinnedSystemHelper(t *testing.T) {
	onMac(t, "27.0", t.TempDir())
	adminHelper(t, "exit 0")
	confirm.HelperCDHash = strings.Repeat("a", 40)
	if !outOfBandConfirmCapable() {
		t.Fatal("pinned neighboring confirmation helper was not advertised")
	}
	confirm.HelperCDHash = ""
	if outOfBandConfirmCapable() {
		t.Fatal("un-pinned helper was advertised")
	}
}

func TestDriftApprovalReasonKeepsIdentityAndPathsAheadOfLongText(t *testing.T) {
	state := constraints.State{SessionID: strings.Repeat("session", 20), ProjectRoot: filepath.Join("/tmp", strings.Repeat("project", 20))}
	state.Extracted.Goal = constraints.Goal{Text: strings.Repeat("goal ", 100), Revision: 3}
	pending := constraints.DriftPending{Sequence: 42, Question: strings.Repeat("question ", 100), Result: constraints.DriftResult{Signals: []constraints.DriftSignal{
		{Path: "desktop/src/first-sensitive-path.ts"}, {Path: "desktop/src/second-sensitive-path.ts"}, {Path: "desktop/src/third.ts"},
	}}}
	reason := driftApprovalReason(state, pending)
	for _, want := range []string{"Allow this exact call for the rest of the session", "Paths:", "first-sensitive-path.ts", "second-sensitive-path.ts", "+1 more", "Project:", "Session:", "Action: #42", "Question:", "Goal:"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("reason %q does not contain %q", reason, want)
		}
	}
	if len([]rune(reason)) > 280 {
		t.Fatalf("reason is %d runes", len([]rune(reason)))
	}
}

func TestCurrentDriftQuestionRejectsRecoveryAndSelectsExactSimilarReview(t *testing.T) {
	isolateHome(t)
	_, _, revision := seedDesktopDriftReview(t, "desktop-drift-similar")
	scope := goalScopeOf(t, "desktop-drift-similar")
	s, _ := constraints.Load(scope)
	other := s.Drift.PendingQuestions[0]
	other.ID = "D-FEDCBA0987654321"
	other.Result.ActionKey = "other-action"
	s.Drift.PendingQuestions = append(s.Drift.PendingQuestions, other)
	got, ok := currentDriftQuestion(s, other.ID, revision)
	if !ok || got.Result.ActionKey != "other-action" {
		t.Fatalf("selected %+v, %v", got, ok)
	}
	s.Recovery = &constraints.Recovery{Reason: "state unavailable", At: time.Now().UTC()}
	if _, ok := currentDriftQuestion(s, other.ID, revision); ok {
		t.Fatal("recovery state accepted an approval")
	}
}

func gateWrite(t *testing.T, scope constraints.Scope, root, rel, id string) hookflow.LocalGateResult {
	t.Helper()
	return gateWriteContent(t, scope, root, rel, "x", id)
}

// gateWriteContent runs one Write of content to root/rel through the local
// gate; a different content is a different call.
func gateWriteContent(t *testing.T, scope constraints.Scope, root, rel, content, id string) hookflow.LocalGateResult {
	t.Helper()
	in, _ := json.Marshal(map[string]string{"file_path": filepath.Join(root, filepath.FromSlash(rel)), "content": content})
	return hookflow.LocalGate(context.Background(), &bytes.Buffer{}, log.New(io.Discard, "", 0), timelineContract{}, scope, root, "Write", in, id)
}

func TestSessionDriftAllowOnceHoldsForTheExactLocalGateCall(t *testing.T) {
	isolateHome(t)
	root := seedDemoSession(t, "desktop-drift-gate")
	scope := goalScopeOf(t, "desktop-drift-gate")
	if err := devconfig.WriteConfig(devconfig.DefaultConfigPath(), devconfig.Update{LocalConstraints: &devconfig.LocalConstraintsConfig{Action: devconfig.LocalActionBlock}}); err != nil {
		t.Fatal(err)
	}
	dir, err := devconfig.IdentityDirFor(scope.Provider)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, constraints.DriftConfigName), []byte(`{"max_files":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.Drift.FilesInSegment = []string{constraints.Canonical(filepath.Join(root, "src/login/previous.ts"))}
		s.Drift.CoverageExact = true
		s.Extracted.Constraints = []constraints.Constraint{{UID: "deny", ID: "C-1", Text: "leave forbidden alone", Source: constraints.SourceCLI, Revision: 1,
			Check: &constraints.Check{Kind: constraints.KindPathScope, Status: constraints.CheckConfirmed, Root: root, Deny: []string{filepath.Join(root, "forbidden/**")}}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		gateWrite(t, scope, root, "src/api/a.ts", "ask-"+strconv.Itoa(i))
	}
	s, _ := constraints.Load(scope)
	pending := constraints.PendingDriftQuestions(s)
	if len(pending) != 1 {
		t.Fatalf("pending = %+v", pending)
	}
	r, err := resolveSession("desktop-drift-gate", nil)
	if err != nil {
		t.Fatal(err)
	}
	approveDesktopDrift(t, func(io.Writer, string) error { return nil })
	a, _, errb := testApp(nil)
	args := []string{"session", "drift", "allow-once", "--session-ref", r.token(), "--goal-revision", strconv.Itoa(s.EffectiveGoal().Revision), pending[0].ID}
	if code := a.run(args); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !gateWrite(t, scope, root, "src/api/b.ts", "changed-action").Handled {
		t.Fatal("changed action used the exact-action grant")
	}
	if !gateWrite(t, scope, root, "forbidden/x.ts", "explicit-constraint").Handled {
		t.Fatal("explicit constraint was bypassed by drift approval")
	}
	if !gateWriteContent(t, scope, root, "src/api/a.ts", "changed", "changed-content").Handled {
		t.Fatal("a call with a changed argument used the exact-call grant")
	}
	if gateWrite(t, scope, root, "src/api/a.ts", "exact-retry").Handled {
		t.Fatal("exact retry was not allowed")
	}
	// The approval holds for this exact call for the rest of the session;
	// one changed argument is asked again.
	if gateWrite(t, scope, root, "src/api/a.ts", "reuse").Handled {
		t.Fatal("the identical call was asked again after allow-once")
	}
}

func TestDriftApprovalErrorFailsClosedWhenNativePromptIsUnavailable(t *testing.T) {
	err := driftApprovalError("openbox session drift allow-once", errNoOutOfBandConfirm)
	var machine *machineInputError
	if !errors.As(err, &machine) || machine.code != "confirm_unavailable" {
		t.Fatalf("error = %#v", err)
	}
}
