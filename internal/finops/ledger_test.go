package finops

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

func enabledStore(t *testing.T) (*Store, Status) {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	status, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	status, err = s.Configure(SettingsRequest{OperationID: "enable", Epoch: status.Epoch, ExpectedRevision: status.Revision, Enabled: &yes})
	if err != nil {
		t.Fatal(err)
	}
	return s, status
}
func observation(epoch uint64, id string) Observation {
	return Observation{ID: id, Epoch: epoch, Provider: "claude-code", Project: "project", SessionID: "session", SourceID: "native", CanonicalID: id, Lane: "hook", Granularity: "call", Model: "unknown", Purpose: "coding", SourceTime: time.Date(2026, 11, 16, 0, 0, 1, 0, time.UTC), Raw: Tokens{Input: Ptr(10), Output: Ptr(4), CacheRead: Ptr(3), CacheWrite: Ptr(2)}, CacheSemantics: "separate", Evidence: "metadata_only"}
}
func title(s string) *string { return &s }
func summary(t *testing.T, s *Store) Summary {
	t.Helper()
	v, e := s.Summary(Query{})
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func TestNormalizationPreservesNullableDimensions(t *testing.T) {
	cases := []struct {
		name         string
		raw          Tokens
		semantics    string
		input, total *int64
	}{{"claude", Tokens{Input: Ptr(10), Output: Ptr(4), CacheRead: Ptr(3), CacheWrite: Ptr(2), Reasoning: Ptr(2)}, "separate", Ptr(10), Ptr(19)}, {"codex", Tokens{Input: Ptr(10), Output: Ptr(4), CacheRead: Ptr(3), Reasoning: Ptr(2)}, "subset", Ptr(7), Ptr(14)}, {"missing", Tokens{Input: Ptr(10), Output: Ptr(4)}, "separate", Ptr(10), nil}, {"reported total only", Tokens{Total: Ptr(42)}, "separate", nil, Ptr(42)}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o, e := Normalize(Observation{Raw: c.raw, CacheSemantics: c.semantics})
			if e != nil {
				t.Fatal(e)
			}
			if !reflect.DeepEqual(o.Tokens.Input, c.input) || !reflect.DeepEqual(o.Tokens.Total, c.total) {
				t.Fatalf("got %+v", o.Tokens)
			}
		})
	}
}
func TestReplayCanonicalCorrectionConservation(t *testing.T) {
	s, status := enabledStore(t)
	o := observation(status.Epoch, "one")
	for i := 0; i < 3; i++ {
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	o.ID = "two"
	o.CanonicalID = "two"
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	initial := summary(t, s)
	if initial.Coding.Units != 2 || *initial.Coding.Tokens.Total != 38 {
		t.Fatalf("inflated: %+v", initial)
	}
	create, err := s.Mutate(Mutation{OperationID: "create", Epoch: status.Epoch, ExpectedRevision: status.Revision, Action: "create", Project: "project", Title: title("Feature"), Type: title("feature"), ObservationIDs: []string{"one", "two"}})
	if err != nil {
		t.Fatal(err)
	}
	split, err := s.Mutate(Mutation{OperationID: "split", Epoch: status.Epoch, ExpectedRevision: create.Revision, Action: "split", WorkItemID: create.WorkItemID, Project: "project", Title: title("Fix"), Type: title("bugfix"), ObservationIDs: []string{"two"}})
	if err != nil {
		t.Fatal(err)
	}
	merged, err := s.Mutate(Mutation{OperationID: "merge", Epoch: status.Epoch, ExpectedRevision: split.Revision, Action: "merge", WorkItemID: split.WorkItemID, TargetID: create.WorkItemID})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Mutate(Mutation{OperationID: "undo", Epoch: status.Epoch, ExpectedRevision: merged.Revision, Action: "undo", UndoOperationID: "merge"})
	if err != nil {
		t.Fatal(err)
	}
	after := summary(t, s)
	if !reflect.DeepEqual(initial.Coding, after.Coding) {
		t.Fatal("correction changed measured usage")
	}
	if err = s.Rebuild(); err != nil {
		t.Fatal(err)
	}
	rebuilt := summary(t, s)
	if !reflect.DeepEqual(after, rebuilt) {
		t.Fatalf("rebuild differs: %+v / %+v", after, rebuilt)
	}
}
func TestSourceAtomicCASAndSnapshot(t *testing.T) {
	s, status := enabledStore(t)
	o := observation(status.Epoch, "one")
	u := SourceUpdate{Epoch: status.Epoch, Key: "source", Cursor: json.RawMessage(`{"offset":1}`), Observations: []Observation{o}}
	if err := s.UpdateSource(u); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSource(u); !errors.Is(err, ErrConflict) {
		t.Fatalf("want conflict: %v", err)
	}
	first := summary(t, s)
	o.ID = "two"
	o.CanonicalID = "two"
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	pinned, err := s.Summary(Query{SnapshotSequence: &first.Sequence})
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Coding.Units != 1 {
		t.Fatal("snapshot drift")
	}
	if got := summary(t, s); got.Coding.Units != 2 {
		t.Fatal("latest missing")
	}
}
func TestClearFencesLateWritersAndSurvivesInterruptedClear(t *testing.T) {
	s, status := enabledStore(t)
	o := observation(status.Epoch, "one")
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	cleared, err := s.Configure(SettingsRequest{OperationID: "clear", Epoch: status.Epoch, ExpectedRevision: status.Revision, Clear: true})
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	_, err = s.Configure(SettingsRequest{OperationID: "reenable", Epoch: cleared.Epoch, ExpectedRevision: cleared.Revision, Enabled: &yes})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Record(o); !errors.Is(err, ErrEpoch) {
		t.Fatalf("stale writer: %v", err)
	}
	if got := summary(t, s); got.Coding.Units != 0 {
		t.Fatal("history resurrected")
	}
	current, _ := s.Status()
	b, _ := json.Marshal(current.Epoch + 1)
	if err = s.atomic("epoch.json", b); err != nil {
		t.Fatal(err)
	}
	recovered, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Epoch != current.Epoch+1 {
		t.Fatal("clear fence ignored")
	}
}
func TestJournalIncompleteTailAndCorruption(t *testing.T) {
	s, status := enabledStore(t)
	if err := s.Record(observation(status.Epoch, "one")); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(s.dir, "journal.jsonl")
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0600)
	f.WriteString(`{"incomplete":`)
	f.Close()
	if got := summary(t, s); got.Coding.Units != 1 {
		t.Fatal("lost complete record")
	}
	b, _ := os.ReadFile(p)
	b[len(b)/2] ^= 1
	if err := os.WriteFile(p, b, 0600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(s.dir, "head.json"))
	if _, err := s.Status(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("corruption not detected: %v", err)
	}
}
func TestConcurrentWritersRetryWithoutInflation(t *testing.T) {
	s, status := enabledStore(t)
	var wg sync.WaitGroup
	for n := 0; n < 5; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				o := observation(status.Epoch, fmt.Sprintf("%d-%d", n, i))
				for tries := 0; tries < 100; tries++ {
					err := s.Record(o)
					if err == nil {
						break
					}
					if !errors.Is(err, ErrUnavailable) {
						t.Error(err)
						return
					}
					time.Sleep(time.Millisecond)
				}
			}
		}(n)
	}
	wg.Wait()
	if got := summary(t, s); got.Coding.Units != 50 {
		t.Fatalf("units=%d", got.Coding.Units)
	}
}
