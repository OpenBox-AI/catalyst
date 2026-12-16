package finops

import (
	"errors"
	"testing"
	"time"
)

func storedItem(t *testing.T, s *Store, id string) WorkItem {
	t.Helper()
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	item, ok := st.Items[id]
	if !ok {
		t.Fatalf("no item %q", id)
	}
	return item
}

func candidateFor(t *testing.T, s *Store, epoch uint64, id string) (TitleCandidate, bool) {
	t.Helper()
	list, err := s.TitleCandidates(epoch)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.ItemID == id {
			return c, true
		}
	}
	return TitleCandidate{}, false
}

// failedPromptItem queues the standard job, fails its classification and
// returns the work item its prompt names.
func failedPromptItem(t *testing.T, s *Store, status Status) string {
	t.Helper()
	turnObservation(t, s, status.Epoch, "u1", "turn")
	j := queuedJob(t, s, status)
	if err := s.FinishJob(JobResult{JobID: j.ID, Epoch: j.Epoch, State: "failed", Error: "classification_unavailable"}); err != nil {
		t.Fatal(err)
	}
	return unitWork(t, s)["u1"]
}

func TestAbstainedClassificationLandsTheModelTitle(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "u1", "turn")
	j := queuedJob(t, s, status)
	if err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: "Search box for receipts", Type: "unknown", Activity: "unknown", Confidence: "low"}); err != nil {
		t.Fatal(err)
	}
	item := storedItem(t, s, unitWork(t, s)["u1"])
	if item.Title != "Search box for receipts" || item.TitleSource != "model" || item.Provenance != "provisional" {
		t.Fatalf("abstained work %+v", item)
	}
	if _, listed := candidateFor(t, s, status.Epoch, item.ID); listed {
		t.Fatal("model-named work listed for a new title")
	}
}

func TestAbstainedClassificationWithoutTitleKeepsThePromptTitle(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "u1", "turn")
	j := queuedJob(t, s, status)
	if err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Status: "abstained", Confidence: "unknown"}); err != nil {
		t.Fatal(err)
	}
	item := storedItem(t, s, unitWork(t, s)["u1"])
	if item.Title != "Add a search box" || item.TitleSource != "prompt" {
		t.Fatalf("fallback work %+v", item)
	}
	// The job's context is gone; the prompt-derived title is the input.
	c, listed := candidateFor(t, s, status.Epoch, item.ID)
	if !listed || c.Text != "Add a search box" || c.Title != item.Title || c.Source != "prompt" {
		t.Fatalf("candidate %+v listed %v", c, listed)
	}
}

func TestFailedClassificationTitleSourceAndRetryNaming(t *testing.T) {
	s, status := enabledStore(t)
	id := failedPromptItem(t, s, status)
	if item := storedItem(t, s, id); item.TitleSource != "prompt" {
		t.Fatalf("failed classification named %+v", item)
	}
	// A failed job keeps its context: the item's own prompt is the input.
	if c, listed := candidateFor(t, s, status.Epoch, id); !listed || c.Text != "Add a search box" || c.Provider != "claude-code" || c.Project != "project" {
		t.Fatalf("candidate %+v listed %v", c, listed)
	}
	later(s, 2*time.Minute)
	retry, err := s.ClaimJob(DispatchKey("", "claude-code", "project", "session"), status.Epoch)
	if err != nil || retry == nil {
		t.Fatalf("retry %v %v", retry, err)
	}
	// An abstaining retry with a title renames the work its failure created.
	if err := s.ApplySuggestion(SuggestionResult{JobID: retry.ID, Epoch: retry.Epoch, InputRevision: retry.InputRevision, CorrectionRevision: retry.CorrectionRevision, Title: "Receipt search", Type: "unknown", Activity: "unknown", Confidence: "low"}); err != nil {
		t.Fatal(err)
	}
	if item := storedItem(t, s, id); item.Title != "Receipt search" || item.TitleSource != "model" {
		t.Fatalf("retry left %+v", item)
	}
}

func TestConfidentClassificationIsModelNamed(t *testing.T) {
	s, status := enabledStore(t)
	id := classify(t, s, status, "s1", "Build desktop app")
	if item := storedItem(t, s, id); item.TitleSource != "model" {
		t.Fatalf("classified work %+v", item)
	}
}

func TestDateTitleWithoutPromptTextIsKept(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "old", "a")
	later(s, time.Hour)
	if _, err := s.AssignUnattributed(status.Epoch); err != nil {
		t.Fatal(err)
	}
	id := unitWork(t, s)["old"]
	if item := storedItem(t, s, id); item.TitleSource != "date" {
		t.Fatalf("catch-up work %+v", item)
	}
	if _, listed := candidateFor(t, s, status.Epoch, id); listed {
		t.Fatal("a date title with no prompt text was listed")
	}
	// A later prompt of the same session gives the work something to describe.
	current, _ := s.Status()
	if err := s.Enqueue(Job{ID: "job2", Epoch: status.Epoch, Provider: "claude-code", EvidencePolicy: "capture_permitted_nonprivate", SessionID: "session", Project: "project", TurnID: "b", CorrectionRevision: current.Revision, Context: "Speed up the receipts query"}); err != nil {
		t.Fatal(err)
	}
	if c, listed := candidateFor(t, s, status.Epoch, id); !listed || c.Text != "Speed up the receipts query" || c.Source != "date" {
		t.Fatalf("candidate %+v listed %v", c, listed)
	}
}

func TestApplyTitleReplacesOnlyTheTitleItRead(t *testing.T) {
	s, status := enabledStore(t)
	id := failedPromptItem(t, s, status)
	before := storedItem(t, s, id)
	if ok, err := s.ApplyTitle(status.Epoch, id, "Something else", "Receipt search"); err != nil || ok {
		t.Fatalf("applied over a changed title: %v %v", ok, err)
	}
	if _, err := s.ApplyTitle(status.Epoch, id, before.Title, "two\nlines"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid title error %v", err)
	}
	if ok, err := s.ApplyTitle(status.Epoch, id, before.Title, "Receipt search"); err != nil || !ok {
		t.Fatalf("apply %v %v", ok, err)
	}
	after := storedItem(t, s, id)
	if after.Title != "Receipt search" || after.TitleSource != "model" || !after.UpdatedAt.Equal(before.UpdatedAt) || after.Provenance != "provisional" {
		t.Fatalf("retitled %+v", after)
	}
	if ok, err := s.ApplyTitle(status.Epoch, id, before.Title, "Other"); err != nil || ok {
		t.Fatalf("second apply %v %v", ok, err)
	}
	if _, listed := candidateFor(t, s, status.Epoch, id); listed {
		t.Fatal("retitled work listed again")
	}
}

func TestDeveloperNamedWorkIsNeverRetitled(t *testing.T) {
	s, status := enabledStore(t)
	id := failedPromptItem(t, s, status)
	read := storedItem(t, s, id).Title
	current, _ := s.Status()
	if _, err := s.Mutate(Mutation{OperationID: "rename", Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "update", WorkItemID: id, Title: title("My named work")}); err != nil {
		t.Fatal(err)
	}
	if item := storedItem(t, s, id); item.TitleSource != "" || item.Provenance != "developer" {
		t.Fatalf("renamed work %+v", item)
	}
	if _, listed := candidateFor(t, s, status.Epoch, id); listed {
		t.Fatal("developer-named work listed")
	}
	if ok, err := s.ApplyTitle(status.Epoch, id, read, "Receipt search"); err != nil || ok {
		t.Fatalf("developer name replaced: %v %v", ok, err)
	}
	// A developer status change on untouched work also keeps it as is.
	s2, status2 := enabledStore(t)
	id2 := failedPromptItem(t, s2, status2)
	read2 := storedItem(t, s2, id2).Title
	current, _ = s2.Status()
	done := "completed"
	if _, err := s2.Mutate(Mutation{OperationID: "done", Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "update", WorkItemID: id2, Status: &done}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s2.ApplyTitle(status2.Epoch, id2, read2, "Receipt search"); err != nil || ok {
		t.Fatalf("developer-touched work retitled: %v %v", ok, err)
	}
}

func TestTitleCandidatesSkipAliasPartialAndModelNamedLegacyWork(t *testing.T) {
	s, status := enabledStore(t)
	id := failedPromptItem(t, s, status)
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	base := st.Items[id]
	// Work a fallback named before automatic typing (its prompt "Add a search
	// box" now types it feature) was always General, which legacy items read.
	base.Type = "other"
	put := func(item WorkItem) { st.Items[item.ID] = item }
	alias := base
	alias.ID, alias.AliasOf = fallbackID("alias"), id
	put(alias)
	partial := base
	partial.ID, partial.Partial = fallbackID("partial"), true
	put(partial)
	// Items written before title sources existed.
	legacyPrompt := base
	legacyPrompt.ID, legacyPrompt.TitleSource, legacyPrompt.Title = fallbackID("legacy-prompt"), "", "refactor the billing module please"
	put(legacyPrompt)
	legacyDate := base
	legacyDate.ID, legacyDate.TitleSource, legacyDate.Title = fallbackID("legacy-date"), "", "project work, Nov 17, 2:05 PM"
	put(legacyDate)
	legacyModel := base
	legacyModel.ID, legacyModel.TitleSource, legacyModel.Title = fallbackID("legacy-model"), "", "Receipt search"
	put(legacyModel)
	st.Suggestions["retry"] = SuggestionResult{JobID: "retry", WorkItemID: legacyModel.ID, Title: "Receipt search"}
	legacyTyped := base
	legacyTyped.ID, legacyTyped.TitleSource, legacyTyped.Title, legacyTyped.Type = fallbackID("legacy-typed"), "", "Receipt export", "feature"
	put(legacyTyped)
	got := map[string]TitleCandidate{}
	for _, c := range titleCandidates(st) {
		got[c.ItemID] = c
	}
	for _, skipped := range []string{alias.ID, partial.ID, legacyDate.ID, legacyModel.ID, legacyTyped.ID} {
		if _, ok := got[skipped]; ok {
			t.Errorf("listed %s: %+v", skipped, got[skipped])
		}
	}
	if c, ok := got[legacyPrompt.ID]; !ok || c.Source != "prompt" || c.Text != legacyPrompt.Title {
		t.Errorf("legacy prompt title %+v listed %v", c, ok)
	}
	if _, ok := got[id]; !ok {
		t.Error("untouched prompt-named work not listed")
	}
}

func TestCatchUpDescribesTheItemsOwnPromptNotALaterOne(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "u1", "turn")
	j := queuedJob(t, s, status)
	if err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Status: "abstained", Confidence: "unknown"}); err != nil {
		t.Fatal(err)
	}
	id := unitWork(t, s)["u1"]
	current, _ := s.Status()
	if err := s.Enqueue(Job{ID: "job2", Epoch: status.Epoch, Provider: "claude-code", EvidencePolicy: "capture_permitted_nonprivate", SessionID: "session", Project: "project", TurnID: "turn2", CorrectionRevision: current.Revision, Context: "ok commit it"}); err != nil {
		t.Fatal(err)
	}
	if c, listed := candidateFor(t, s, status.Epoch, id); !listed || c.Text != "Add a search box" {
		t.Fatalf("candidate %+v listed %v", c, listed)
	}
}

func TestModelTitleCopyingThePromptLineIsNotAModelTitle(t *testing.T) {
	s, status := enabledStore(t)
	turnObservation(t, s, status.Epoch, "u1", "turn")
	j := queuedJob(t, s, status)
	if err := s.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: "add a search box.", Type: "unknown", Activity: "unknown", Confidence: "low"}); err != nil {
		t.Fatal(err)
	}
	id := unitWork(t, s)["u1"]
	if item := storedItem(t, s, id); item.TitleSource != "prompt" {
		t.Fatalf("copied prompt line recorded as %+v", item)
	}
	if _, err := s.ApplyTitle(status.Epoch, id, "Add a search box", "Add a search box!"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("copied title error %v", err)
	}
}

func TestWorkACorrectionPointsAtIsNotRetitled(t *testing.T) {
	s, status := enabledStore(t)
	id := failedPromptItem(t, s, status)
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	item := st.Items[id]
	after := newPatch()
	after.Items[id] = &item
	st.Corrections["assign"] = correction{ID: "assign", Action: "assign", After: after}
	for _, c := range titleCandidates(st) {
		if c.ItemID == id {
			t.Fatal("work a live correction wrote was listed; renaming it would block its undo")
		}
	}
}

func TestQueueExpiryIsRecordedApartFromAFailure(t *testing.T) {
	s, status := enabledStore(t)
	j := queuedJob(t, s, status)
	if err := s.FinishJob(JobResult{JobID: j.ID, Epoch: j.Epoch, State: "failed", Error: "queue_expired"}); err != nil {
		t.Fatal(err)
	}
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Jobs[j.ID].LastError; got != "queue_expired" {
		t.Fatalf("last error %q", got)
	}
}

func TestApplyDateTitleReplacesAPromptLineOnlyWhileUntouched(t *testing.T) {
	s, status := enabledStore(t)
	id := failedPromptItem(t, s, status)
	before := storedItem(t, s, id)
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	want := fallbackTitle("", projectLabels(st)["project"], localTime(st.Head.Control, before.CreatedAt))
	if ok, err := s.ApplyDateTitle(status.Epoch, id, "Something else"); err != nil || ok {
		t.Fatalf("applied over a changed title: %v %v", ok, err)
	}
	if ok, err := s.ApplyDateTitle(status.Epoch, id, before.Title); err != nil || !ok {
		t.Fatalf("date title %v %v", ok, err)
	}
	after := storedItem(t, s, id)
	if after.Title != want || after.TitleSource != "date" || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("dated %+v, want %q", after, want)
	}
	if ok, err := s.ApplyDateTitle(status.Epoch, id, after.Title); err != nil || ok {
		t.Fatalf("a date title was dated again: %v %v", ok, err)
	}
	// A developer rename wins.
	s2, status2 := enabledStore(t)
	id2 := failedPromptItem(t, s2, status2)
	read := storedItem(t, s2, id2).Title
	current, _ := s2.Status()
	if _, err := s2.Mutate(Mutation{OperationID: "rename", Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "update", WorkItemID: id2, Title: title("My named work")}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s2.ApplyDateTitle(status2.Epoch, id2, read); err != nil || ok {
		t.Fatalf("developer name replaced: %v %v", ok, err)
	}
	if got := storedItem(t, s2, id2).Title; got != "My named work" {
		t.Fatalf("title %q", got)
	}
}
