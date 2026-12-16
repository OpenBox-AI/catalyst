package constraints

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func obligationState(sid string) State {
	s := fill(State{}, sc(sid))
	s.Extracted.Goal = Goal{Text: "finish this task", Revision: 1}
	return s
}

func obligationRule() ActiveRule {
	return ActiveRule{UID: "private-1", RevisionUID: "rev1", Source: SourceRepo, Text: "Run `go test ./...` before handoff."}
}

func TestObligationAcknowledgmentWorkAndFreshness(t *testing.T) {
	s := obligationState("test-observer")
	r := obligationRule()
	ref := TrackObligation(&s, r, s.ProjectRoot, "reminder")
	foreign := obligationState("test-foreign")
	TrackObligation(&foreign, r, s.ProjectRoot, "reminder")
	if AcknowledgeObligation(&foreign, ref) == nil || AcknowledgeObligation(&s, ref) != nil || s.FollowThrough.Items[0].Delivered {
		t.Fatal("cross-session acknowledgment or receipt confusion")
	}
	if !DeliverObligation(&s, ref) || DeliverObligation(&s, ref) || len(OutstandingObligations(s)) != 1 {
		t.Fatal("repeat delivery or false satisfaction")
	}
	work := TextHash("work1")
	ReviseObligationWork(&s, ref, work)
	if ObserveObligation(&s, ref, "I ran the tests", ObligationSatisfied) || ObserveObligation(&s, ref, TextHash("another revision"), ObligationSatisfied) {
		t.Fatal("unbound evidence accepted")
	}
	if !ObserveObligation(&s, ref, work, ObligationSatisfied) || len(OutstandingObligations(s)) != 0 {
		t.Fatal("direct observation failed")
	}
	o := s.FollowThrough.Items[0]
	if o.proven(o.CheckedAt.Add(observationLife)) {
		t.Fatal("expired proof")
	}
	s.FollowThrough.Items[0].Outcome = ObligationNotApplicable
	if len(OutstandingObligations(s)) != 1 {
		t.Fatal("measurement applied to a different outcome")
	}
	if !ObserveObligation(&s, ref, work, ObligationSatisfied) {
		t.Fatal("fresh observation rejected")
	}
	work2 := TextHash("work2")
	if !ReviseObligationWork(&s, ref, work2) || len(OutstandingObligations(s)) != 1 || ObserveObligation(&s, ref, work, ObligationSatisfied) {
		t.Fatal("regression lost")
	}
	o2 := &s.FollowThrough.Items[0]
	o2.Prerequisite = true
	if !ObserveObligation(&s, ref, work2, ObligationViolation) {
		t.Fatal("missed prerequisite")
	}
	ReviseObligationWork(&s, ref, work)
	if ObserveObligation(&s, ref, work, ObligationSatisfied) {
		t.Fatal("later success erased missed prerequisite")
	}
	r.Text += " Changed."
	newRef := TrackObligation(&s, r, s.ProjectRoot, "reminder")
	if newRef == ref || len(s.FollowThrough.Items) != 1 || AcknowledgeObligation(&s, ref) == nil {
		t.Fatal("stale rule accepted")
	}
	s.FollowThrough.Dismissals = []HandoffDismissal{{Binding: TextHash("dismissed"), At: time.Now().UTC()}}
	s.Drift.Segment++
	if AcknowledgeObligation(&s, newRef) == nil || TrackObligation(&s, r, s.ProjectRoot, "reminder") == newRef {
		t.Fatal("new task used old state")
	}
	if len(s.FollowThrough.Dismissals) != 1 {
		t.Fatal("new task lost dismissal history")
	}
}

func TestObligationMissedPreEditApprovalSurvivesSubsequentWork(t *testing.T) {
	const source = "Obtain explicit developer approval before editing `config.yaml`."
	for _, mode := range []string{"reminder", "enforced"} {
		s := obligationState("approval-" + mode)
		r := obligationRule()
		r.Method = MethodJudged
		r.Text = "Evaluate the edit against the rule."
		ref := TrackObligation(&s, r, s.ProjectRoot, mode)
		work := TextHash("measured edit")
		ReviseObligationWork(&s, ref, work)
		if !ObserveObligation(&s, ref, work, ObligationViolation) {
			t.Fatal("failed to record contradiction")
		}
		TrackObligation(&s, r, s.ProjectRoot, mode, source)
		old := s.FollowThrough.Items[0]
		if !old.Prerequisite {
			t.Fatal("missed timing was not classified")
		}
		for _, later := range []string{work, TextHash("successful later edit")} {
			ReviseObligationWork(&s, ref, later)
			if ObserveObligation(&s, ref, later, ObligationSatisfied) || ObserveObligation(&s, ref, later, ObligationNotApplicable) {
				t.Fatal("later observation cleared missed approval")
			}
		}
		now := s.FollowThrough.Items[0]
		if old != now || len(OutstandingObligations(s)) != 1 {
			t.Fatalf("lost original violation: %+v -> %+v", old, now)
		}
	}
}

func TestObligationRecognizesOnlyWholeAuthoredApprovalDuties(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"Get approval before editing.", true}, {"Do not make changes without permission.", true},
		{"Never edit files before obtaining human approval.", true}, {"Require approval before making any edits.", true},
		{"Ask for approval after editing.", false}, {"Ask for approval before editing unless it is a typo.", false},
		{"Example: get approval before editing.", false}, {"Do not require approval before editing.", false},
		{"Get approval before editing and run tests before delivery.", false},
	} {
		s := obligationState("whole-instruction")
		r := obligationRule()
		r.Text = tc.text
		r.Method = MethodExact
		ref := TrackObligation(&s, r, s.ProjectRoot, "enforced")
		o := s.FollowThrough.Items[0]
		if o.Prerequisite != tc.want || o.Outcome != ObligationUnverified {
			t.Errorf("%q: %+v", tc.text, o)
		}
		work := TextHash("later action")
		ReviseObligationWork(&s, ref, work)
		if tc.want && ObserveObligation(&s, ref, work, ObligationSatisfied) {
			t.Fatal("later action established prior consent")
		}
	}
	s := obligationState("compiled")
	r := obligationRule()
	r.Method = MethodJudged
	r.Text = "Get approval before editing."
	TrackObligation(&s, r, s.ProjectRoot, "enforced")
	if s.FollowThrough.Items[0].Prerequisite {
		t.Fatal("compiled criterion treated as original instruction")
	}
}

func TestObligationStoreConcurrencyRetentionAndPrivacy(t *testing.T) {
	isolate(t)
	scope := sc("locked")
	scope.RuleDecisionsOnly = true
	// Only a proposed review is retained for a recording-excluded session.
	_, err := Update(scope, func(s *State) error {
		TrackObligation(s, obligationRule(), "private owner body", "reminder")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	before, err := Load(scope)
	if err != nil || len(before.FollowThrough.Items) != 0 {
		t.Fatalf("ordinary excluded action retained: %v", err)
	}
	const n = 12
	done := make(chan error, n)
	for i := range n {
		go func() {
			_, err := Update(scope, func(s *State) error {
				r := obligationRule()
				r.UID = fmt.Sprintf("rule-%d", i)
				TrackObligation(s, r, "private owner body", "reminder")
				s.FollowThrough.PendingRepair = "unverified"
				s.FollowThrough.Dismissals = []HandoffDismissal{{Binding: TextHash("closed"), At: time.Now().UTC()}}
				return nil
			})
			done <- err
		}()
	}
	for range n {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	s, err := Load(scope)
	if err != nil || len(s.FollowThrough.Items) != n {
		t.Fatalf("lost update: %v, %d", err, len(s.FollowThrough.Items))
	}
	dir, err := SessionsDir(scope.Provider)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rule-decisions-"+scope.Key()+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private owner body", "go test ./...", "dismissals"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("stored raw content %q", secret)
		}
	}
	foreign, err := Load(sc("other"))
	if err != nil || len(foreign.FollowThrough.Items) != 0 {
		t.Fatal("cross-session data")
	}
	ref := s.FollowThrough.Items[0].Ref
	_, err = Update(scope, func(st *State) error { AcknowledgeObligation(st, ref); return errors.New("interrupted") })
	s, _ = Load(scope)
	if err == nil || s.FollowThrough.Items[0].Acknowledged {
		t.Fatal("interrupted update persisted")
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err = Load(scope)
	if err != nil || len(OutstandingObligations(s)) == 0 || HandoffBinding(s) != "" {
		t.Fatal("corrupt record accepted")
	}
	var old State
	if err := json.Unmarshal([]byte(`{"goal":{"text":"original"}}`), &old); err != nil || old.EffectiveGoal().Text != "original" || HandoffBinding(old) != "" {
		t.Fatalf("legacy state: %v", err)
	}
}

func TestObligationTransferDoesNotGrantOrRefreshEvidence(t *testing.T) {
	src, dst := obligationState("from"), obligationState("to")
	r := obligationRule()
	ref := TrackObligation(&src, r, src.ProjectRoot, "reminder")
	work := TextHash("dirty files")
	ReviseObligationWork(&src, ref, work)
	if !ObserveObligation(&src, ref, work, ObligationSatisfied) {
		t.Fatal("record direct observation")
	}
	src.FollowThrough.Pending = "old"
	src.FollowThrough.Grant = &HandoffException{Signature: "old"}
	AcknowledgeObligation(&src, ref)
	if !TransferOpenObligations(&dst, src) || dst.FollowThrough.Grant != nil || dst.FollowThrough.Pending != "" || len(OutstandingObligations(dst)) != 1 || dst.FollowThrough.Items[0].Acknowledged {
		t.Fatal("unverified transfer accepted evidence or old grant")
	}
	dr := dst.FollowThrough.Items[0].Ref
	ReviseObligationWork(&dst, dr, TextHash("new tree"))
	if TransferObligation(&dst, src, dr, ref, work) {
		t.Fatal("accepted wrong tree")
	}
	ReviseObligationWork(&dst, dr, work)
	if TransferObligation(&dst, src, dr, ref, work) || len(OutstandingObligations(dst)) != 1 {
		t.Fatal("source measurement released the recipient")
	}
	if !ObserveObligation(&dst, dr, work, ObligationSatisfied) || len(OutstandingObligations(dst)) != 0 {
		t.Fatal("recipient's independent measurement failed")
	}
	other := obligationState("different")
	other.Extracted.Goal.Text = "unrelated"
	if TransferOpenObligations(&other, src) {
		t.Fatal("cross-task transfer")
	}
}

func TestObligationHandoffRequiresConfirmedCurrentOneTimeGrant(t *testing.T) {
	s := obligationState("release")
	r := obligationRule()
	TrackObligation(&s, r, s.ProjectRoot, "enforced")
	s.FollowThrough.Snapshot = TextHash("checkout")
	b := HandoffBinding(s)
	s.FollowThrough.Pending = b
	if err := AuthorizeHandoff(&s, b); !errors.Is(err, approvalsig.ErrNeedsConfirmation) || ConsumeHandoff(&s, b) {
		t.Fatalf("self-authorized: %v", err)
	}
	approvalsigtest.Confirmed(t, false)
	if err := AuthorizeHandoff(&s, b); err != nil {
		t.Fatal(err)
	}
	save := s.FollowThrough.Snapshot
	s.FollowThrough.Snapshot = TextHash("changed dirty file")
	if ConsumeHandoff(&s, b) {
		t.Fatal("stale snapshot")
	}
	s.FollowThrough.Snapshot = save
	grant := s.FollowThrough.Grant
	oldClock := nowFn
	t.Cleanup(func() { nowFn = oldClock })
	nowFn = func() time.Time { return grant.Expires }
	if ConsumeHandoff(&s, b) {
		t.Fatal("expired exception")
	}
	nowFn = oldClock
	if !ConsumeHandoff(&s, b) || ConsumeHandoff(&s, b) || len(OutstandingObligations(s)) != 1 || HandoffBinding(s) == b {
		t.Fatal("duplicate release or mislabeled satisfaction")
	}
	r.Source = SourceOrg
	r.UID = "organization"
	TrackObligation(&s, r, s.ProjectRoot, "enforced")
	b = HandoffBinding(s)
	s.FollowThrough.Pending = b
	if AuthorizeHandoff(&s, b) == nil {
		t.Fatal("overrode organizational rule")
	}
}

func TestObligationRequiredSuiteRecognizer(t *testing.T) {
	for _, tc := range []struct {
		rule, cmd string
		want      bool
	}{
		{"Run `go test ./...` before handoff.", "go test -count=1 ./...", true},
		{"Run go test ./...", "go test -count=1 ./...", true},
		{"go test -race -count=1 ./internal/a ./internal/b", "go test -race -count=1 ./internal/a ./internal/b", true},
		{"Run go test ./...", "go test ./...", false},
		{"Never run go test ./...", "go test -count=1 ./...", false},
		{"Run go test ./... and document the result.", "go test -count=1 ./...", false},
		{"Run go test ./pkg", "go test -count=1 ./unrelated", false},
		{"Run go test ./...", "go test -count=1 ./... || true", false},
		{"Run go test ./...", "go test -count=1 -run=NoSuchTest ./...", false},
		{"Run go test ../../elsewhere", "go test -count=1 ../../elsewhere", false},
		{"Run go test ./...", "printf 'go test -count=1 ./...'", false},
		{"Run go test ./...", "go test -count=1 ./...\ntrue", false},
	} {
		if got := MatchRequiredSuite(tc.rule, tc.cmd); got != tc.want {
			t.Errorf("%q / %q = %v", tc.rule, tc.cmd, got)
		}
	}
}

func TestObligationDamagedInventoryAndMetadataCannotAuthorize(t *testing.T) {
	s := obligationState("damaged")
	r := obligationRule()
	r.Source = SourceOrg
	ref := TrackObligation(&s, r, s.ProjectRoot, "enforced")
	s.FollowThrough.Snapshot = TextHash("tree")
	s.FollowThrough.Items[0].Source = SourceRepo
	b := HandoffBinding(s)
	s.FollowThrough.Pending = b
	approvalsigtest.Confirmed(t, false)
	if AcknowledgeObligation(&s, ref) == nil || AuthorizeHandoff(&s, b) == nil {
		t.Fatal("tampered rule owner trusted")
	}
	for i := 0; i <= maxObligations; i++ {
		r.UID = fmt.Sprintf("item-%d", i)
		TrackObligation(&s, r, s.ProjectRoot, "enforced")
	}
	if len(s.FollowThrough.Items) != maxObligations || !s.FollowThrough.Overflow || HandoffBinding(s) != "" || len(OutstandingObligations(s)) == 0 {
		t.Fatal("inventory overflow disappeared")
	}
}

func TestObligationMeasurementsDoNotSurviveReloadOrReplay(t *testing.T) {
	for _, outcome := range []string{ObligationSatisfied, ObligationNotApplicable} {
		s := obligationState("measurement-scope")
		ref := TrackObligation(&s, obligationRule(), s.ProjectRoot, "enforced")
		work := TextHash("measured input")
		ReviseObligationWork(&s, ref, work)
		if !ObserveObligation(&s, ref, work, outcome) || len(OutstandingObligations(s)) != 0 {
			t.Fatal("direct input was not accepted")
		}
		raw, err := json.Marshal(s)
		if err != nil || bytes.Contains(raw, []byte(`"proof"`)) || bytes.Contains(raw, []byte(s.FollowThrough.Items[0].measured)) {
			t.Fatalf("transient measurement persisted: %v", err)
		}
		BeginHandoffMeasurement(&s)
		if got := OutstandingObligations(s); len(got) != 1 || got[0].Outcome != ObligationUnverified {
			t.Fatal("a second measurement pass trusted previous observations")
		}
		// Older records could contain a signed proof. Its content is immaterial
		// because the current reader only accepts a live measurement.
		for _, b := range [][]byte{raw, bytes.Replace(raw, []byte(`"checked_at":`), []byte(`"proof":"replayed","checked_at":`), 1)} {
			if !ObserveObligation(&s, ref, work, outcome) || json.Unmarshal(b, &s) != nil {
				t.Fatal("could not reload state")
			}
			s = fill(s, sc("measurement-scope")) // as the session store does after decoding
			o := s.FollowThrough.Items[0]
			if o.Work != work || o.Outcome != outcome || o.CheckedAt.IsZero() {
				t.Fatal("historical observation metadata lost")
			}
			if got := OutstandingObligations(s); len(got) != 1 || got[0].Outcome != ObligationUnverified {
				t.Fatal("persisted positive outcome discharged a rule")
			}
		}
	}
}

func TestObligationExceptionSurvivesIndependentRemeasurement(t *testing.T) {
	s := obligationState("mixed-measurement")
	r := obligationRule()
	ref := TrackObligation(&s, r, s.ProjectRoot, "reminder")
	r.UID = "unresolved"
	TrackObligation(&s, r, s.ProjectRoot, "reminder")
	work := TextHash("direct input")
	ReviseObligationWork(&s, ref, work)
	ObserveObligation(&s, ref, work, ObligationSatisfied)
	s.FollowThrough.Snapshot = TextHash("checkout")
	b := HandoffBinding(s)
	s.FollowThrough.Pending = b
	approvalsigtest.Confirmed(t, false)
	if err := AuthorizeHandoff(&s, b); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(s)
	if err != nil || json.Unmarshal(raw, &s) != nil {
		t.Fatal("could not reload grant")
	}
	s = fill(s, sc("mixed-measurement"))
	if ConsumeHandoff(&s, b) {
		t.Fatal("released without rechecking the formerly satisfied rule")
	}
	BeginHandoffMeasurement(&s)
	if !ObserveObligation(&s, ref, work, ObligationSatisfied) {
		t.Fatal("direct measurement was not recorded")
	}
	if got := HandoffBinding(s); got != b {
		t.Fatalf("fresh binding %q differs from proposal %q; gaps %+v", got, b, OutstandingObligations(s))
	}
	if !ConsumeHandoff(&s, b) {
		t.Fatal("fresh approved proposal was not released")
	}
	if ConsumeHandoff(&s, b) {
		t.Fatal("proposal released twice")
	}
}
