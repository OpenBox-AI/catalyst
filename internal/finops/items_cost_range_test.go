package finops

import (
	"slices"
	"testing"
	"time"
)

// costRangeStore records four work items: "priced" and "unpriced" with
// ordinary usage, "uncertain" whose only usage is uncertain, and "idle"
// whose usage falls before the queried day while the item itself was
// touched inside it.
func costRangeStore(t *testing.T) (*Store, Query) {
	t.Helper()
	s, status := enabledStore(t)
	inside := time.Date(2026, 11, 16, 0, 0, 1, 0, time.UTC)
	fixtures := []struct {
		id, model, overlap string
		at                 time.Time
	}{
		{"priced", "claude-opus-5-5", "", inside},
		{"unpriced", "unknown", "", inside},
		{"uncertain", "claude-opus-5-5", "inconsistent_usage", inside},
		{"idle", "claude-opus-5-5", "", inside.AddDate(0, 0, -3)},
	}
	for _, f := range fixtures {
		o := observation(status.Epoch, f.id)
		o.Model, o.Overlap, o.SourceTime = f.model, f.overlap, f.at
		o.Raw = Tokens{Input: Ptr(10), Output: Ptr(1000), CacheRead: Ptr(0), CacheWrite: Ptr(0)}
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
		current, _ := s.Status()
		if _, err := s.Mutate(Mutation{OperationID: f.id, Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "create", Project: "project", Title: title(f.id), ObservationIDs: []string{f.id}}); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 1)
	return s, Query{Start: &start, End: &end}
}

func itemTitles(items Items) []string {
	titles := []string{}
	for _, item := range items.Items {
		titles = append(titles, item.Title)
	}
	return titles
}

func TestItemsSortByCostHidesWorkWithNoUsageInRange(t *testing.T) {
	s, q := costRangeStore(t)
	q.Sort = "cost"
	items, err := s.Items(q)
	if err != nil {
		t.Fatal(err)
	}
	titles := itemTitles(items)
	if slices.Contains(titles, "idle") {
		t.Fatalf("work with no usage in range listed: %v", titles)
	}
	for _, want := range []string{"priced", "unpriced", "uncertain"} {
		if !slices.Contains(titles, want) {
			t.Fatalf("%s missing from cost order: %v", want, titles)
		}
	}
	if items.Total != 3 || titles[0] != "priced" || items.Items[0].Totals.PricedUnits != 1 {
		t.Fatalf("total %d order %v", items.Total, titles)
	}
}

func TestItemsSortByCostPagesAfterHidingIdleWork(t *testing.T) {
	s, q := costRangeStore(t)
	q.Sort, q.Limit, q.Offset = "cost", 2, 2
	items, err := s.Items(q)
	if err != nil {
		t.Fatal(err)
	}
	if items.Total != 3 || len(items.Items) != 1 || items.Items[0].Title == "idle" {
		t.Fatalf("total %d page %v", items.Total, itemTitles(items))
	}
}

func TestItemsDefaultSortStillListsWorkTouchedInRange(t *testing.T) {
	s, q := costRangeStore(t)
	items, err := s.Items(q)
	if err != nil {
		t.Fatal(err)
	}
	if titles := itemTitles(items); items.Total != 4 || !slices.Contains(titles, "idle") {
		t.Fatalf("default order changed: total %d %v", items.Total, titles)
	}
}
