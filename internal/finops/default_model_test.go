package finops

import (
	"testing"
	"time"
)

// A classification that could not start because no default model is chosen
// is reported by name, and the job is offered again once the cooldown passes.
func TestMissingDefaultModelIsReportedAndRetried(t *testing.T) {
	s, status := enabledStore(t)
	now := s.now()
	s.now = func() time.Time { return now }
	ref := sessionToken("a")
	j := Job{ID: "job", Epoch: status.Epoch, Provider: "codex", Project: "project", SessionID: "job", SessionRef: ref, CorrectionRevision: status.Revision}
	if err := s.Enqueue(j); err != nil {
		t.Fatal(err)
	}
	key := DispatchKey(ref, j.Provider, j.Project, j.SessionID)
	now = now.Add(3 * time.Second)
	claimed, err := s.ClaimJob(key, status.Epoch)
	if err != nil || claimed == nil {
		t.Fatalf("claim %+v %v", claimed, err)
	}
	if err := s.FinishJob(JobResult{JobID: claimed.ID, Epoch: status.Epoch, State: "failed", Error: "default_model_missing"}); err != nil {
		t.Fatal(err)
	}
	sum, err := s.Summary(Query{SessionRef: ref})
	if err != nil || sum.Coverage.Reasons["default_model_missing"] != 1 || sum.Coverage.AnalysisRetryPending != 1 {
		t.Fatalf("coverage %+v %v", sum.Coverage, err)
	}
	now = now.Add(61 * time.Second)
	if again, err := s.ClaimJob(key, status.Epoch); err != nil || again == nil {
		t.Fatalf("job not offered again after the cooldown: %+v %v", again, err)
	}
}
