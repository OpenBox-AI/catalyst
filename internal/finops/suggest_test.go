package finops

import (
	"errors"
	"testing"
	"time"
)

func queuedJob(t *testing.T, s *Store, status Status) Job {
	t.Helper()
	j := Job{ID: "job", Epoch: status.Epoch, Provider: "claude-code", EvidencePolicy: "capture_permitted_nonprivate", SessionID: "session", Project: "project", TurnID: "turn", CorrectionRevision: status.Revision, Context: "Add a search box"}
	if err := s.Enqueue(j); err != nil {
		t.Fatal(err)
	}
	now := s.now().Add(3 * time.Second)
	s.now = func() time.Time { return now }
	got, err := s.ClaimJob(DispatchKey("", "claude-code", "project", "session"), status.Epoch)
	if err != nil || got == nil {
		t.Fatalf("claim %v %v", got, err)
	}
	return *got
}
func TestSuggestionCorrectionEpochAndAttemptFences(t *testing.T) {
	s, status := enabledStore(t)
	j := queuedJob(t, s, status)
	for _, id := range []string{"a", "a", "b"} {
		if _, err := s.RegisterAttempt(j.ID, j.Epoch, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.RegisterAttempt(j.ID, j.Epoch, "c"); !errors.Is(err, ErrConflict) {
		t.Fatal("third execution allowed")
	}
	result := SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: "Search", Type: "feature", Activity: "implement", Confidence: "high", Model: "test", OperationVersion: "1", EvidenceRefs: []string{j.ID}}
	_, err := s.Mutate(Mutation{OperationID: "manual", Epoch: j.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Title: title("Developer choice")})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ApplySuggestion(result); !errors.Is(err, ErrConflict) {
		t.Fatalf("manual edit did not win: %v", err)
	}
	current, _ := s.Status()
	_, err = s.Configure(SettingsRequest{OperationID: "clear", Epoch: current.Epoch, ExpectedRevision: current.Revision, Clear: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ApplySuggestion(result); !errors.Is(err, ErrEpoch) {
		t.Fatalf("late result after clear: %v", err)
	}
}
func TestSuggestionFutureTurnBindingAndContinuationAcceptance(t *testing.T) {
	s, status := enabledStore(t)
	j := queuedJob(t, s, status)
	r := SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: "Search", Type: "feature", Activity: "implement", Confidence: "high"}
	if err := s.ApplySuggestion(r); err != nil {
		t.Fatal(err)
	}
	o := observation(j.Epoch, "late")
	o.TurnID = "turn"
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.Receipt(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(receipt.Units) != 1 || receipt.Units[0].Allocation == nil || receipt.Units[0].Allocation.Provenance != "provisional" {
		t.Fatal("late exact-turn usage not attached")
	}
}
func TestJobDebounceCoalesceAndPrivacy(t *testing.T) {
	s, status := enabledStore(t)
	j := Job{ID: "j", Epoch: status.Epoch, Provider: "claude-code", SessionID: "session", Project: "project", CorrectionRevision: status.Revision, Context: "private"}
	if err := s.Enqueue(j); !errors.Is(err, ErrInvalid) {
		t.Fatal("missing evidence policy accepted")
	}
	j.Context = ""
	if err := s.Enqueue(j); err != nil {
		t.Fatal(err)
	}
	if err := s.Enqueue(j); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ClaimJob(DispatchKey("", "claude-code", "project", "session"), status.Epoch); err != nil || got != nil {
		t.Fatal("debounce bypassed")
	}
	status, _ = s.Status()
	if status.PendingJobs != 1 {
		t.Fatalf("coalesce: %d", status.PendingJobs)
	}
}
func TestManualUnassignSurvivesMeasurementReplay(t *testing.T) {
	s, status := enabledStore(t)
	j := queuedJob(t, s, status)
	if err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: "Search", Type: "feature", Activity: "implement", Confidence: "high"}); err != nil {
		t.Fatal(err)
	}
	o := observation(j.Epoch, "late")
	o.TurnID = "turn"
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	_, err := s.Mutate(Mutation{OperationID: "unassign", Epoch: j.Epoch, ExpectedRevision: status.Revision, Action: "unassign", ObservationIDs: []string{o.ID}})
	if err != nil {
		t.Fatal(err)
	}
	o.ID = "replay"
	o.MeasurementRevision = 2
	if err = s.Record(o); err != nil {
		t.Fatal(err)
	}
	r, err := s.Receipt(Query{WorkItemID: "unassigned"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 1 {
		t.Fatal("replay undid manual unassignment")
	}
}
func TestNewPromptSupersedesPendingJobs(t *testing.T) {
	s, status := enabledStore(t)
	for _, id := range []string{"first", "second", "third"} {
		if err := s.Enqueue(Job{ID: id, Epoch: status.Epoch, Provider: "claude-code", Project: "project", SessionID: "session", CorrectionRevision: status.Revision}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.Status()
	if got.PendingJobs != 1 {
		t.Fatalf("pending=%d", got.PendingJobs)
	}
	now := s.now().Add(3 * time.Second)
	s.now = func() time.Time { return now }
	j, err := s.ClaimJob(DispatchKey("", "claude-code", "project", "session"), status.Epoch)
	if err != nil || j == nil || j.ID != "third" {
		t.Fatalf("latest prompt: %v %v", j, err)
	}
	if err = s.FinishJob(JobResult{JobID: j.ID, Epoch: j.Epoch, State: "abstained"}); err != nil {
		t.Fatal(err)
	}
	sessions, err := s.PendingSessions(status.Epoch)
	if err != nil || len(sessions) != 0 {
		t.Fatal("old prompt respawned a worker")
	}
}
