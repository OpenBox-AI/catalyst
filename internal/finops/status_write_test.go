package finops

import (
	"encoding/json"
	"testing"
	"time"
)

// setStatus applies a status-only update at the store's current revision.
func setStatus(t *testing.T, s *Store, id, op, status string) {
	t.Helper()
	current, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mutate(Mutation{OperationID: op, Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "update", WorkItemID: id, Status: &status}); err != nil {
		t.Fatal(err)
	}
}

func TestStatusOnlyUpdateKeepsAutomaticWorkAutomatic(t *testing.T) {
	s, status := enabledStore(t)
	id := failedPromptItem(t, s, status)
	if !provisionalTitle(storedItem(t, s, id)) {
		t.Fatal("setup: the prompt-named item should start provisional")
	}
	setStatus(t, s, id, "done", "completed")
	item := storedItem(t, s, id)
	if item.Status != "completed" || item.Provenance != "provisional" || !provisionalTitle(item) {
		t.Fatalf("status %q provenance %q provisional %v; want completed, provisional, true", item.Status, item.Provenance, provisionalTitle(item))
	}
}

func TestUpdateThatRenamesStillMarksDeveloperWork(t *testing.T) {
	s, status := enabledStore(t)
	id := failedPromptItem(t, s, status)
	current, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Mutate(Mutation{OperationID: "rename", Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "update", WorkItemID: id, Title: title("Named")}); err != nil {
		t.Fatal(err)
	}
	if got := storedItem(t, s, id).Provenance; got != "developer" {
		t.Fatalf("provenance %q, want developer", got)
	}
}

func TestStatusAtMovesOnEveryStatusWrite(t *testing.T) {
	s, status := enabledStore(t)
	id := failedPromptItem(t, s, status)
	var previous time.Time
	for i, op := range []string{"keep-1", "keep-2"} {
		later(s, time.Hour)
		setStatus(t, s, id, op, "in_progress")
		item := storedItem(t, s, id)
		if item.StatusAt == nil || !item.StatusAt.Equal(s.now().UTC()) {
			t.Fatalf("write %d: status_at %v, want %v", i+1, item.StatusAt, s.now().UTC())
		}
		if !item.StatusAt.After(previous) {
			t.Fatalf("write %d: status_at %v did not move past %v", i+1, item.StatusAt, previous)
		}
		previous = *item.StatusAt
	}
}

func TestWorkCreatedByADeveloperRecordsItsStatusTime(t *testing.T) {
	s, task := outcomeTask(t, testRepo, t.TempDir())
	item := storedItem(t, s, task)
	if item.StatusAt == nil || !item.StatusAt.Equal(item.CreatedAt) {
		t.Fatalf("status_at %v, want the creation time %v", item.StatusAt, item.CreatedAt)
	}
}

func TestStatusSinceForWorkFromBeforeStatusAt(t *testing.T) {
	created, updated := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC), time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	for status, want := range map[string]time.Time{"in_progress": created, "completed": updated, "abandoned": updated} {
		var item WorkItem
		if err := json.Unmarshal([]byte(`{"id":"work-1","status":"`+status+`","created_at":"2026-11-01T10:00:00Z","updated_at":"2026-11-03T10:00:00Z"}`), &item); err != nil {
			t.Fatal(err)
		}
		if item.StatusAt != nil {
			t.Fatalf("%s: status_at %v, want nil", status, item.StatusAt)
		}
		if !item.StatusSince().Equal(want) {
			t.Fatalf("%s: StatusSince %v, want %v", status, item.StatusSince(), want)
		}
	}
}

func TestWorkWhoseStatusWasSetIsNeverFoldedAway(t *testing.T) {
	s, _ := enabledStore(t)
	older, newer := s.now().Add(-time.Hour), s.now()
	st := newState()
	st.Items["work-old"] = WorkItem{ID: "work-old", Project: "p", Title: "Build desktop app", Status: "in_progress", Provenance: "provisional", CreatedAt: older}
	st.Items["work-new"] = WorkItem{ID: "work-new", Project: "p", Title: "Build desktop app", Status: "in_progress", Provenance: "provisional", CreatedAt: newer}
	if got := s.foldPatches(st); len(got) != 1 || got[0].id != "work-new" {
		t.Fatalf("setup: folds %+v, want the newer duplicate folded", got)
	}
	done := st.Items["work-new"]
	done.Status, done.StatusAt = "completed", &newer
	st.Items["work-new"] = done
	if got := s.foldPatches(st); len(got) != 0 {
		t.Fatalf("folds %+v, want none: the developer's status would be lost", got)
	}
}
