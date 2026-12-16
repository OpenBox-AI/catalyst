package finops

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestCanonicalConflictIndependentOfLexicalOrdering(t *testing.T) {
	for _, ids := range [][]string{{"a", "b", "c"}, {"c", "a", "b"}, {"b", "c", "a"}} {
		st := newState()
		for i, id := range ids {
			o := observation(1, id)
			o.CanonicalID = "same"
			o.Generation = &SourceGeneration{Generation: "first"}
			if i == 1 {
				o.Generation.Generation = "other"
			}
			o.MeasurementRevision = uint64(i + 1)
			o.Raw.Input = Ptr(int64(10 + i))
			st.Observations[id] = o
		}
		units := canonicalUnits(st)
		if len(units) != 1 || units[0].Accounting != "uncertain" {
			t.Fatalf("IDs%v chose %+v", ids, units)
		}
	}
}
func TestClearRetryAfterLostResponseAndFreshInstallationEpoch(t *testing.T) {
	s, status := enabledStore(t)
	req := SettingsRequest{OperationID: "clear", Epoch: status.Epoch, ExpectedRevision: status.Revision, Clear: true}
	first, err := s.Configure(req)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Configure(req)
	if err != nil || again.Epoch != first.Epoch || again.Revision != first.Revision {
		t.Fatalf("retry %+v %v", again, err)
	}
	home := filepath.Dir(s.dir)
	if err = os.RemoveAll(s.dir); err != nil {
		t.Fatal(err)
	}
	if err = s.Record(observation(status.Epoch, "late")); !errors.Is(err, ErrDisabled) {
		t.Fatal("late writer recreated purgedstore")
	}
	if _, err = os.Stat(s.dir); !os.IsNotExist(err) {
		t.Fatal("purged store recreated")
	}
	fresh, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := fresh.Status()
	yes := true
	st, err = fresh.Configure(SettingsRequest{OperationID: "new-enable", Epoch: st.Epoch, Enabled: &yes})
	if err != nil {
		t.Fatal(err)
	}
	if st.Epoch == status.Epoch || st.Epoch > uint64(MaxSafeInteger) {
		t.Fatal("fresh epoch unsafe")
	}
}
func TestSettingsDoNotDuplicateRateSnapshots(t *testing.T) {
	s, status := enabledStore(t)
	for n := 0; n < 30; n++ {
		zone := "UTC"
		next, err := s.Configure(SettingsRequest{OperationID: fmt.Sprint("settings-", n), Epoch: status.Epoch, ExpectedRevision: status.Revision, Timezone: &zone})
		if err != nil {
			t.Fatal(err)
		}
		status = next
	}
	err := s.withLock(func() error {
		st, e := s.loadState(0)
		if e != nil {
			return e
		}
		if len(st.Rates) != len(PackagedRates()) || len(st.Head.Control.Rates) != len(PackagedRates()) {
			t.Fatal("rates grew")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
func TestCorrectionHistoryPersistsAndTracksUndoability(t *testing.T) {
	s, status := enabledStore(t)
	created, err := s.Mutate(Mutation{OperationID: "create", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Title: title("Original")})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := s.Mutate(Mutation{OperationID: "rename", Epoch: status.Epoch, ExpectedRevision: created.Revision, Action: "update", WorkItemID: created.WorkItemID, Title: title("Updated")})
	if err != nil {
		t.Fatal(err)
	}
	reopened, _ := Open(filepath.Dir(s.dir))
	r, err := reopened.Receipt(Query{WorkItemID: created.WorkItemID})
	if err != nil {
		t.Fatal(err)
	}
	if r.CorrectionsTotal != 2 || len(r.Corrections) != 2 {
		t.Fatalf("history %+v", r.Corrections)
	}
	flags := map[string]bool{}
	for _, c := range r.Corrections {
		flags[c.OperationID] = c.Undoable
	}
	if flags["create"] || !flags["rename"] {
		t.Fatal("undoability does not match current state")
	}
	_, err = reopened.Mutate(Mutation{OperationID: "undo", Epoch: status.Epoch, ExpectedRevision: updated.Revision, Action: "undo", UndoOperationID: "rename"})
	if err != nil {
		t.Fatal(err)
	}
}
func TestNumericRangeRejectsUnsafeAggregates(t *testing.T) {
	a := Totals{Tokens: Tokens{Total: Ptr(MaxSafeInteger)}}
	if err := mergeTotals(&a, Totals{Tokens: Tokens{Total: Ptr(1)}}); !errors.Is(err, ErrNumericRange) {
		t.Fatal("unsafe sum accepted")
	}
	s, status := enabledStore(t)
	for i := 0; i < 2; i++ {
		o := observation(status.Epoch, fmt.Sprint(i))
		o.Raw = Tokens{Input: Ptr(MaxSafeInteger/2 + 1), Output: Ptr(0), CacheRead: Ptr(0), CacheWrite: Ptr(0)}
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Summary(Query{}); !errors.Is(err, ErrNumericRange) {
		t.Fatalf("unsafe public summary: %v", err)
	}
	if !errors.Is(numericError(errors.New("SQL logic error: integer overflow")), ErrNumericRange) {
		t.Fatal("SQLite overflow not typed")
	}
}
func TestRetentionCleansJobsBindingsAndUnallocatedTitles(t *testing.T) {
	s, status := enabledStore(t)
	j := queuedJob(t, s, status)
	if err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: "Old private label", Type: "feature", Activity: "implement", Confidence: "high"}); err != nil {
		t.Fatal(err)
	}
	_, err := s.Mutate(Mutation{OperationID: "empty", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Title: title("Never allocated")})
	if err != nil {
		t.Fatal(err)
	}
	o := observation(status.Epoch, "old")
	if err = s.Record(o); err != nil {
		t.Fatal(err)
	}
	if err = s.Maintain(s.now().AddDate(0, 0, 91)); err != nil {
		t.Fatal(err)
	}
	err = s.withLock(func() error {
		st, e := s.loadState(0)
		if e != nil {
			return e
		}
		if len(st.Jobs) != 0 || len(st.Head.Control.JobIndex) != 0 || len(st.Head.Control.Bindings) != 0 || st.Head.Control.PendingJobs != 0 {
			t.Fatal("retention left queued metadata")
		}
		for _, item := range st.Items {
			if item.Title != "Expired work item" {
				t.Fatal("expired label retained")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
func TestInclusiveAndCurrentSessionSuggestionReceipt(t *testing.T) {
	s, status := enabledStore(t)
	j := queuedJob(t, s, status)
	first := SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: "Feature", Type: "feature", Activity: "implement", Confidence: "high"}
	if err := s.ApplySuggestion(first); err != nil {
		t.Fatal(err)
	}
	if err := s.Enqueue(Job{ID: "next", Epoch: status.Epoch, Provider: "claude-code", Project: "project", SessionID: "session", TurnID: "next-turn", CorrectionRevision: status.Revision}); err != nil {
		t.Fatal(err)
	}
	now := s.now().Add(3 * time.Second)
	s.now = func() time.Time { return now }
	next, err := s.ClaimJob(DispatchKey("", "claude-code", "project", "session"), status.Epoch)
	if err != nil || next == nil || next.CurrentTitle != "Feature" {
		t.Fatalf("continuation context %+v %v", next, err)
	}
	first.JobID = next.ID
	first.InputRevision = next.InputRevision
	first.ContinuationID = next.CurrentItemID
	if err = s.ApplySuggestion(first); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.Receipt(Query{WorkItemID: next.CurrentItemID})
	if err != nil || len(receipt.Suggestions) != 2 {
		t.Fatalf("suggestions %+v %v", receipt.Suggestions, err)
	}
	for i, purpose := range []string{"coding", "openbox_analysis"} {
		o := observation(status.Epoch, fmt.Sprint(i))
		o.Purpose = purpose
		if err = s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	got := summary(t, s)
	want := Totals{Reported: map[string]int64{}}
	if err = mergeTotals(&want, got.Coding); err != nil {
		t.Fatal(err)
	}
	if err = mergeTotals(&want, got.Analysis); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Inclusive, want) {
		t.Fatal("inclusive differs")
	}
}

func TestRetentionWithoutObservationsExpiresMetadataAfterReopen(t *testing.T) {
	s, status := enabledStore(t)
	oldJob := queuedJob(t, s, status)
	if err := s.ApplySuggestion(SuggestionResult{JobID: oldJob.ID, Epoch: oldJob.Epoch, InputRevision: oldJob.InputRevision, CorrectionRevision: oldJob.CorrectionRevision, Title: "Expired suggestion label", Type: "feature", Activity: "implement", Confidence: "high"}); err != nil {
		t.Fatal(err)
	}
	oldItem, err := s.Mutate(Mutation{OperationID: "old-item", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Title: title("Never allocated label")})
	if err != nil {
		t.Fatal(err)
	}
	oldRequest := CollectionRequest{ID: "old-pending", Kind: "prompt", Epoch: status.Epoch, Provider: "claude-code", SessionID: "session", Checkout: filepath.Dir(s.dir), Context: "Expired prompt canary", EvidencePolicy: "capture_permitted_nonprivate", ObservedAt: s.now()}
	if err = s.EnqueueCollection(oldRequest); err != nil {
		t.Fatal(err)
	}
	oldCompleted := oldRequest
	oldCompleted.ID = "old-completed"
	oldCompleted.Context = ""
	if err = s.EnqueueCollection(oldCompleted); err != nil {
		t.Fatal(err)
	}
	if err = s.CompleteCollection(status.Epoch, oldCompleted.ID); err != nil {
		t.Fatal(err)
	}
	now := s.now().AddDate(0, 0, 91)
	s.now = func() time.Time { return now }
	if err = s.Enqueue(Job{ID: "recent-job", Epoch: status.Epoch, Provider: "claude-code", SessionID: "recent-session", Project: "project", CorrectionRevision: oldItem.Revision}); err != nil {
		t.Fatal(err)
	}
	recentItem, err := s.Mutate(Mutation{OperationID: "recent-item", Epoch: status.Epoch, ExpectedRevision: oldItem.Revision, Action: "create", Project: "project", Title: title("Retained recent label")})
	if err != nil {
		t.Fatal(err)
	}
	recentRequest := oldRequest
	recentRequest.ID = "recent-pending"
	recentRequest.Context = "Retained prompt"
	recentRequest.ObservedAt = now
	if err = s.EnqueueCollection(recentRequest); err != nil {
		t.Fatal(err)
	}
	recentCompleted := recentRequest
	recentCompleted.ID = "recent-completed"
	recentCompleted.Context = ""
	if err = s.EnqueueCollection(recentCompleted); err != nil {
		t.Fatal(err)
	}
	if err = s.CompleteCollection(status.Epoch, recentCompleted.ID); err != nil {
		t.Fatal(err)
	}
	if err = s.Maintain(now); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(filepath.Dir(s.dir))
	if err != nil {
		t.Fatal(err)
	}
	err = reopened.withLock(func() error {
		st, e := reopened.loadState(0)
		if e != nil {
			return e
		}
		if len(st.Observations) != 0 {
			t.Fatal("test unexpectedly has observations")
		}
		if len(st.Jobs) != 1 || st.Jobs["recent-job"].ID == "" || len(st.Head.Control.JobIndex) != 1 {
			t.Fatal("job retention ignored metadata-only ledger")
		}
		if st.Head.Control.PendingJobs != 1 {
			t.Fatal("pending job count not rebuilt")
		}
		if len(st.Corrections) != 1 || st.Corrections["recent-item"].ID == "" {
			t.Fatal("correction retention wrong")
		}
		if st.Items[oldItem.WorkItemID].Title != "Expired work item" || st.Items[recentItem.WorkItemID].Title != "Retained recent label" {
			t.Fatal("item retention wrong")
		}
		if len(st.Head.Control.Collections) != 1 || st.Head.Control.Collections["recent-pending"].ID == "" {
			t.Fatal("pending collection retention wrong")
		}
		if len(st.Head.Control.CompletedCollections) != 1 || st.Head.Control.CompletedCollections["recent-completed"].IsZero() {
			t.Fatal("completed collection retention wrong")
		}
		if len(st.Head.Control.Bindings) != 0 || !st.Head.Control.Partial {
			t.Fatal("expired collection gap or old turn binding missing")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The surviving redacted tombstones alone do not force another compaction.
	before, ok, err := s.readRef()
	if err != nil || !ok {
		t.Fatalf("no store checkpoint (%v)", err)
	}
	if err = reopened.Maintain(now); err != nil {
		t.Fatal(err)
	}
	after, _, err := s.readRef()
	if err != nil {
		t.Fatal(err)
	}
	if before.Stamp != after.Stamp {
		t.Fatal("unchanged metadata-only checkpoint was rewritten")
	}
}

func TestRetentionRestoresCompletedCollectionIndexCapacity(t *testing.T) {
	s, status := enabledStore(t)
	completedAt := s.now()
	// A valid checkpoint fixture exercises the persisted 20k admission boundary
	// without making the test depend on twenty thousand synchronous disk writes.
	err := s.withLock(func() error {
		st, e := s.loadState(0)
		if e != nil {
			return e
		}
		st.Head.Control.CompletedCollections = make(map[string]time.Time, 20000)
		for i := 0; i < 20000; i++ {
			st.Head.Control.CompletedCollections[fmt.Sprintf("completed-%05d", i)] = completedAt
		}
		st.Head.Offset = 0
		st.Head.LastStart = 0
		b, e := checkpointBytes(st)
		if e != nil {
			return e
		}
		if e = s.atomic("checkpoint.json.gz", b); e != nil {
			return e
		}
		if e = s.atomic("journal.jsonl", nil); e != nil {
			return e
		}
		st.Head.CheckpointStamp = s.checkpointStamp()
		return s.saveHead(st.Head)
	})
	if err != nil {
		t.Fatal(err)
	}
	now := completedAt.AddDate(0, 0, 91)
	s.now = func() time.Time { return now }
	req := CollectionRequest{ID: "new-after-retention", Kind: "prompt", Epoch: status.Epoch, Provider: "claude-code", SessionID: "session", Checkout: filepath.Dir(s.dir), ObservedAt: now}
	if err = s.EnqueueCollection(req); !errors.Is(err, ErrCapacity) {
		t.Fatalf("expected persisted index capacity: %v", err)
	}
	if err = s.Maintain(now); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(filepath.Dir(s.dir))
	if err != nil {
		t.Fatal(err)
	}
	reopened.now = func() time.Time { return now }
	err = reopened.withLock(func() error {
		h, e := reopened.loadHead()
		if e != nil {
			return e
		}
		if len(h.Control.CompletedCollections) != 0 {
			t.Fatal("expired completed index survived reopen")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = reopened.EnqueueCollection(req); err != nil {
		t.Fatalf("capacity not recovered: %v", err)
	}
	pending, err := reopened.PendingCollections(status.Epoch, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != req.ID {
		t.Fatalf("new request after recovery: %+v %v", pending, err)
	}
}
