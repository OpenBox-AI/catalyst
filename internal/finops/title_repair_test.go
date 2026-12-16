package finops

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// labelledStore is a ledger whose project "project" is labelled by its
// checkout, openbox-shift-left.
func labelledStore(t *testing.T) (*Store, Status) {
	t.Helper()
	s, status := enabledStore(t)
	o := observation(status.Epoch, "checkout")
	o.Checkout = "/Users/dev/openbox-shift-left"
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	return s, status
}

// putItems writes work items as they stand on a ledger, sources included.
func putItems(t *testing.T, s *Store, items ...WorkItem) {
	t.Helper()
	err := s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		p := newPatch()
		for i := range items {
			p.Items[items[i].ID] = &items[i]
		}
		_, err = s.append(st.Head, transaction{Kind: "suggestion", Patch: &p})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func autoItem(seed, title, source string, created time.Time) WorkItem {
	return WorkItem{ID: fallbackID(seed), Project: "project", Title: title, Type: "other", Status: "in_progress", Provenance: "provisional", CreatedAt: created, UpdatedAt: created, TitleSource: source}
}

func journalLength(t *testing.T, s *Store) int {
	t.Helper()
	return len(journalRecordSizes(t, s))
}

func TestUntimedLegacyDateTitleIsADateWithNothingToDescribe(t *testing.T) {
	s, status := labelledStore(t)
	at := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	item := autoItem("legacy-untimed", "openbox-shift-left work, Nov 16", "", at)
	putItems(t, s, item)
	if got := legacyTitleSource(item, nil); got != "date" {
		t.Fatalf("untimed date title read as %q", got)
	}
	if _, listed := candidateFor(t, s, status.Epoch, item.ID); listed {
		t.Fatal("an untimed date title with no prompt text was sent to the model")
	}
}

func TestUninformativeModelTitlesAreRefused(t *testing.T) {
	for _, tc := range []struct {
		title, label string
		empty        bool
	}{
		{"Openbox shift-left work", "openbox-shift-left", true},
		{"openbox_shift_left session", "openbox-shift-left", true},
		{"Coding work", "Project", false},
		{"Task", "Project", true},
		{"Fix the openbox-shift-left login test", "openbox-shift-left", false},
	} {
		if got := uninformativeTitle(tc.title, tc.label); got != tc.empty {
			t.Errorf("uninformativeTitle(%q, %q) = %v, want %v", tc.title, tc.label, got, tc.empty)
		}
	}
	s, status := labelledStore(t)
	id := failedPromptItem(t, s, status)
	read := storedItem(t, s, id).Title
	if _, err := s.ApplyTitle(status.Epoch, id, read, "Openbox shift-left work"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("uninformative title error %v", err)
	}
	// An abstained classification with that title keeps the prompt title.
	s2, status2 := labelledStore(t)
	turnObservation(t, s2, status2.Epoch, "u1", "turn")
	j := queuedJob(t, s2, status2)
	if err := s2.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: "Openbox shift-left work", Type: "unknown", Activity: "unknown", Confidence: "low"}); err != nil {
		t.Fatal(err)
	}
	if item := storedItem(t, s2, unitWork(t, s2)["u1"]); item.TitleSource != "prompt" {
		t.Fatalf("abstained uninformative title landed: %+v", item)
	}
	// A confident one with that title names nothing either.
	s3, status3 := labelledStore(t)
	turnObservation(t, s3, status3.Epoch, "u1", "turn")
	j = queuedJob(t, s3, status3)
	if err := s3.ApplySuggestion(SuggestionResult{JobID: j.ID, Epoch: j.Epoch, InputRevision: j.InputRevision, CorrectionRevision: j.CorrectionRevision, Title: "Openbox shift-left work", Type: "feature", Activity: "implement", Confidence: "high", EvidenceRefs: []string{j.ID}}); err != nil {
		t.Fatal(err)
	}
	if item := storedItem(t, s3, unitWork(t, s3)["u1"]); item.Title == "Openbox shift-left work" {
		t.Fatalf("confident uninformative title landed: %+v", item)
	}
}

func TestRepairDatesUninformativeTitlesUniquely(t *testing.T) {
	s, status := labelledStore(t)
	same := time.Date(2026, 11, 16, 9, 5, 0, 0, time.UTC)
	items := []WorkItem{
		autoItem("a", "Openbox shift-left work", "model", same),
		autoItem("b", "Openbox shift-left work", "model", same.Add(20*time.Second)),
		autoItem("c", "Openbox shift-left work", "model", same.Add(time.Hour)),
		autoItem("d", "openbox-shift-left work, Nov 17", "", same.Add(24*time.Hour)),
	}
	developer := autoItem("dev", "Openbox shift-left work", "", same)
	developer.Provenance = "developer"
	corrected := autoItem("corrected", "Openbox shift-left work", "model", same)
	putItems(t, s, append(items, developer, corrected)...)
	err := s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		after := newPatch()
		after.Items[corrected.ID] = &corrected
		_, err = s.append(st.Head, transaction{Kind: "correction", Correction: &correction{ID: "assign", Action: "assign", After: after, At: s.now()}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RepairTitles(status.Epoch); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, item := range items {
		got := storedItem(t, s, item.ID)
		if got.TitleSource != "date" || !timedDateTitle(got.Title) || seen[got.Title] {
			t.Fatalf("repaired %+v (seen %v)", got, seen)
		}
		seen[got.Title] = true
	}
	a, b := storedItem(t, s, items[0].ID).Title, storedItem(t, s, items[1].ID).Title
	if !strings.HasSuffix(a, " (2)") && !strings.HasSuffix(b, " (2)") {
		t.Fatalf("same-minute titles %q and %q share no suffix", a, b)
	}
	if got := storedItem(t, s, developer.ID); got.Title != "Openbox shift-left work" {
		t.Fatalf("developer-named work changed: %+v", got)
	}
	if got := storedItem(t, s, corrected.ID); got.Title != "Openbox shift-left work" {
		t.Fatalf("corrected work changed: %+v", got)
	}
	before := journalLength(t, s)
	if n, err := s.RepairTitles(status.Epoch); err != nil || n != 0 || journalLength(t, s) != before {
		t.Fatalf("second repair wrote %d (%v)", n, err)
	}
}

func TestDateTitleOfAPromptItemAvoidsATakenTitle(t *testing.T) {
	s, status := labelledStore(t)
	id := failedPromptItem(t, s, status)
	item := storedItem(t, s, id)
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	taken := fallbackTitle("", projectLabels(st)["project"], localTime(st.Head.Control, item.CreatedAt))
	other := autoItem("other", taken, "date", item.CreatedAt)
	putItems(t, s, other)
	if ok, err := s.ApplyDateTitle(status.Epoch, id, item.Title); err != nil || !ok {
		t.Fatalf("date %v %v", ok, err)
	}
	if got := storedItem(t, s, id).Title; got != taken+" (2)" {
		t.Fatalf("title %q, want %q", got, taken+" (2)")
	}
}

func TestCostSortListsOnlyWorkWithCodingUsage(t *testing.T) {
	s, status := enabledStore(t)
	record := func(id string, change func(*Observation)) {
		o := observation(status.Epoch, id)
		o.Model = "claude-opus-5-5"
		change(&o)
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
		current, _ := s.Status()
		if _, err := s.Mutate(Mutation{OperationID: id, Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "create", Project: "project", Title: title(id), ObservationIDs: []string{id}}); err != nil {
			t.Fatal(err)
		}
	}
	record("analysis", func(o *Observation) { o.Purpose = "openbox_analysis" })
	record("uncertain", func(o *Observation) { o.Overlap = "suspected_duplicate" })
	record("unpriced", func(o *Observation) { o.Model = "unknown" })
	items, err := s.Items(Query{Sort: "cost"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, item := range items.Items {
		got[item.Title] = true
	}
	if got["analysis"] || !got["uncertain"] || !got["unpriced"] {
		t.Fatalf("listed %v", got)
	}
}
