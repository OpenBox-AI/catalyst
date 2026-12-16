package finops

import (
	"testing"
	"time"
)

func TestDispatchIsolatesReusedNativeIDs(t *testing.T) {
	s, status := enabledStore(t)
	jobs := []Job{
		{ID: "canonical-a", SessionRef: sessionToken("a"), Provider: "codex", Project: "project"},
		{ID: "canonical-b", SessionRef: sessionToken("b"), Provider: "codex", Project: "project"},
		{ID: "legacy-codex", Provider: "codex", Project: "project"},
		{ID: "legacy-claude", Provider: "claude-code", Project: "project"},
		{ID: "legacy-checkout", Provider: "codex", Project: "other-project"},
	}
	for i := range jobs {
		j := &jobs[i]
		j.Epoch = status.Epoch
		j.SessionID = "reused"
		j.CorrectionRevision = status.Revision
		if err := s.Enqueue(*j); err != nil {
			t.Fatal(err)
		}
	}
	now := s.now().Add(3 * time.Second)
	s.now = func() time.Time { return now }
	pending, err := s.PendingSessions(status.Epoch)
	if err != nil || len(pending) != len(jobs) {
		t.Fatalf("pending %v %v", pending, err)
	}
	for _, j := range jobs {
		key := DispatchKey(j.SessionRef, j.Provider, j.Project, j.SessionID)
		claimed, err := s.ClaimJob(key, status.Epoch)
		if err != nil || claimed == nil || claimed.ID != j.ID {
			t.Fatalf("claim %s: %+v %v", key, claimed, err)
		}
		if _, err = s.RegisterAttempt(j.ID, status.Epoch, j.ID+"-attempt"); err != nil {
			t.Fatalf("independent cooldown %s: %v", j.ID, err)
		}
	}
	legacy, err := s.LegacyDispatchKeys(status.Epoch, "codex", "reused")
	if err != nil || len(legacy) != 2 {
		t.Fatalf("legacy blocking leaked across canonical/provider scopes: %v %v", legacy, err)
	}
	if claimed, err := s.ClaimJob("reused", status.Epoch); err != nil || claimed != nil {
		t.Fatalf("raw ID must not select arbitrary scope: %+v %v", claimed, err)
	}
}

func TestCoverageIncludesJobsWithoutUsageAndPinsInterruptionClock(t *testing.T) {
	s, status := enabledStore(t)
	now := s.now()
	s.now = func() time.Time { return now }
	ref := sessionToken("a")
	enqueue := func(id, scope string) *Job {
		t.Helper()
		j := Job{ID: id, Epoch: status.Epoch, Provider: "codex", Project: "project", SessionID: id, SessionRef: scope, CorrectionRevision: status.Revision}
		if err := s.Enqueue(j); err != nil {
			t.Fatal(err)
		}
		now = now.Add(3 * time.Second)
		claimed, err := s.ClaimJob(DispatchKey(scope, j.Provider, j.Project, j.SessionID), status.Epoch)
		if err != nil || claimed == nil {
			t.Fatalf("claim %+v %v", claimed, err)
		}
		return claimed
	}
	failed := enqueue("failed", ref)
	if err := s.FinishJob(JobResult{JobID: failed.ID, Epoch: status.Epoch, State: "failed", Error: "classification_unavailable"}); err != nil {
		t.Fatal(err)
	}
	ready, err := s.PendingSessions(status.Epoch)
	if err != nil || len(ready) != 0 {
		t.Fatalf("retry cooldown consumed dispatch quota: %v %v", ready, err)
	}
	first, err := s.Summary(Query{SessionRef: ref})
	if err != nil || first.Coverage.AnalysisFailed != 1 || first.Coverage.AnalysisRetryPending != 1 || first.Analysis.Units != 0 {
		t.Fatalf("no-start failure %+v %v", first, err)
	}
	running := enqueue("running", sessionToken("b"))
	q := Query{SessionRef: running.SessionRef}
	before, err := s.Summary(q)
	if err != nil || before.Coverage.AnalysisPending != 1 || before.Coverage.AnalysisFailed != 0 {
		t.Fatalf("pending %+v %v", before, err)
	}
	now = now.Add(20 * time.Second)
	q.SnapshotSequence = &before.Sequence
	pinned, err := s.Summary(q)
	if err != nil || pinned.Coverage.AnalysisPending != 1 || pinned.Coverage.AnalysisInterrupted != 0 {
		t.Fatalf("snapshot changed %+v %v", pinned, err)
	}
	if err := s.Rebuild(); err != nil {
		t.Fatal(err)
	}
	rebuilt, err := s.Summary(q)
	if err != nil || rebuilt.Coverage.AnalysisPending != 1 || rebuilt.Coverage.AnalysisInterrupted != 0 {
		t.Fatalf("rebuilt snapshot changed %+v %v", rebuilt, err)
	}
	// A new authoritative event advances the status clock; merely reading or
	// rebuilding the same sequence never advances it.
	if err := s.Record(observation(status.Epoch, "clock-event")); err != nil {
		t.Fatal(err)
	}
	q.SnapshotSequence = nil
	after, err := s.Summary(q)
	if err != nil || after.Coverage.AnalysisInterrupted != 1 {
		t.Fatalf("interrupted %+v %v", after, err)
	}
	q.SnapshotSequence = &before.Sequence
	historical, err := s.Summary(q)
	if err != nil || historical.Coverage.AnalysisPending != 1 || historical.Coverage.AnalysisInterrupted != 0 {
		t.Fatalf("historical sequence changed %+v %v", historical, err)
	}
	q.SnapshotSequence = nil
	if err := s.FinishJob(JobResult{JobID: running.ID, Epoch: status.Epoch, State: "stale"}); err != nil {
		t.Fatal(err)
	}
	stale, err := s.Summary(q)
	if err != nil || stale.Coverage.AnalysisInterrupted != 1 {
		t.Fatalf("stale %+v %v", stale, err)
	}
	completed := enqueue("completed", sessionToken("c"))
	if err := s.ApplySuggestion(SuggestionResult{JobID: completed.ID, Epoch: status.Epoch, InputRevision: completed.InputRevision, CorrectionRevision: completed.CorrectionRevision, Title: "Document usage", Type: "docs", Activity: "document", Confidence: "high"}); err != nil {
		t.Fatal(err)
	}
	result, err := s.Summary(Query{SessionRef: completed.SessionRef})
	if err != nil || result.Coverage.AnalysisCompleted != 1 || result.Analysis.Units != 0 {
		t.Fatalf("completed without measurement %+v %v", result, err)
	}
}
