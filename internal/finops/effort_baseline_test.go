package finops

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// pricedUnit records one counted call that cost nanos (none when nanos is 0).
func pricedUnit(t *testing.T, s *Store, epoch uint64, id, project string, nanos int64) {
	t.Helper()
	o := observation(epoch, id)
	o.Project = project
	if nanos > 0 {
		o.Estimate = &Money{Currency: "USD", Nanos: nanos, Source: "test_rate"}
	}
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
}

// taskOf creates a task of the given type holding ids, all under one activity.
func taskOf(t *testing.T, s *Store, op, project, typ, activity string, ids ...string) string {
	t.Helper()
	cur, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Mutate(Mutation{OperationID: op, Epoch: cur.Epoch, ExpectedRevision: cur.Revision, Action: "create", Project: project, Title: title(op), Type: &typ, Activity: &activity, ObservationIDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	return r.WorkItemID
}

func assignTo(t *testing.T, s *Store, op, item, activity string, ids ...string) {
	t.Helper()
	cur, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Mutate(Mutation{OperationID: op, Epoch: cur.Epoch, ExpectedRevision: cur.Revision, Action: "assign", WorkItemID: item, Activity: &activity, ObservationIDs: ids}); err != nil {
		t.Fatal(err)
	}
}

func itemByID(t *testing.T, s *Store, q Query, id string) ItemSummary {
	t.Helper()
	items, err := s.Items(q)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items.Items {
		if it.ID == id {
			return it
		}
	}
	t.Fatalf("no item %s in %+v", id, items.Items)
	return ItemSummary{}
}

func activityCost(e *Effort, key string) int64 {
	for _, g := range e.ByActivity {
		if g.Key == key {
			return g.Totals.EstimatedUSDNanos
		}
	}
	return 0
}

func TestTaskEffortSplitsCountedCostByActivity(t *testing.T) {
	s, status := enabledStore(t)
	pricedUnit(t, s, status.Epoch, "rework", "project", 300)
	pricedUnit(t, s, status.Epoch, "build", "project", 600)
	pricedUnit(t, s, status.Epoch, "unknown", "project", 100)
	pricedUnit(t, s, status.Epoch, "mixed", "project", 50)
	pricedUnit(t, s, status.Epoch, "unpriced", "project", 0)
	dup := observation(status.Epoch, "duplicate")
	dup.Overlap = "hook_model_overlap_unresolved"
	dup.Estimate = &Money{Currency: "USD", Nanos: 7000, Source: "test_rate"}
	if err := s.Record(dup); err != nil {
		t.Fatal(err)
	}
	item := taskOf(t, s, "task", "project", "bugfix", "rework", "rework")
	assignTo(t, s, "build", item, "implement", "build", "unpriced")
	assignTo(t, s, "unknown", item, "unknown", "unknown")
	assignTo(t, s, "mixed", item, "mixed", "mixed")
	assignTo(t, s, "duplicate", item, "rework", "duplicate")

	got := itemByID(t, s, Query{}, item).Effort
	if got == nil {
		t.Fatal("no effort on the task")
	}
	if activityCost(got, "rework") != 300 || activityCost(got, "implement") != 600 || activityCost(got, "unlabelled") != 150 {
		t.Fatalf("split %+v", got.ByActivity)
	}
	var sum int64
	for _, g := range got.ByActivity {
		sum += g.Totals.EstimatedUSDNanos
	}
	if sum != 1050 {
		t.Fatalf("split sums to %d, not the counted cost 1050 (a duplicate counted?)", sum)
	}
	if got.LabelledUSDNanos != 900 || got.UnlabelledUSDNanos != 150 {
		t.Fatalf("labelled %d unlabelled %d", got.LabelledUSDNanos, got.UnlabelledUSDNanos)
	}
	// 300 of 900 labelled; 150 of 1050 unlabelled.
	if got.ReworkShareBP == nil || *got.ReworkShareBP != 3333 || got.UnlabelledShareBP == nil || *got.UnlabelledShareBP != 1428 {
		t.Fatalf("shares rework %v unlabelled %v", got.ReworkShareBP, got.UnlabelledShareBP)
	}
	if !got.Partial {
		t.Fatal("an unpriced unit does not mark the split partial")
	}
}

func TestReworkShareIsAbsentWhenNothingIsLabelled(t *testing.T) {
	s, status := enabledStore(t)
	pricedUnit(t, s, status.Epoch, "a", "project", 400)
	item := taskOf(t, s, "task", "project", "feature", "unknown", "a")
	got := itemByID(t, s, Query{}, item).Effort
	if got == nil || got.ReworkShareBP != nil || got.UnlabelledShareBP == nil || *got.UnlabelledShareBP != 10000 || got.Partial {
		t.Fatalf("effort %+v", got)
	}
}

// typicalTasks records n tasks of typ in project costing base, base+step, ...
func typicalTasks(t *testing.T, s *Store, epoch uint64, prefix, project, typ string, n int, base, step int64) []string {
	t.Helper()
	var ids []string
	for i := range n {
		unit := fmt.Sprintf("%s-unit-%d", prefix, i)
		pricedUnit(t, s, epoch, unit, project, base+int64(i)*step)
		ids = append(ids, taskOf(t, s, fmt.Sprintf("%s-%d", prefix, i), project, typ, "implement", unit))
	}
	return ids
}

func TestBaselineNeedsFiveOtherTasksOfTheTypeInTheProject(t *testing.T) {
	s, status := enabledStore(t)
	fixes := typicalTasks(t, s, status.Epoch, "fix", "project", "bugfix", 5, 1000, 1000) // 1000..5000
	// Neither another project's fixes nor this project's features move it.
	typicalTasks(t, s, status.Epoch, "elsewhere", "other-project", "bugfix", 6, 90000, 0)
	typicalTasks(t, s, status.Epoch, "feature", "project", "feature", 6, 70000, 0)

	// Each fix has only four other fixes: no baseline.
	for _, id := range fixes {
		if b := itemByID(t, s, Query{}, id).Baseline; b != nil {
			t.Fatalf("baseline from four other tasks: %+v", b)
		}
	}
	more := typicalTasks(t, s, status.Epoch, "fix-late", "project", "bugfix", 1, 9000, 0)
	// The newest fix compares with the five earlier ones (median 3000), never itself.
	b := itemByID(t, s, Query{}, more[0]).Baseline
	if b == nil || b.WorkType != "bugfix" || b.Tasks != 5 || b.MedianUSDNanos != 3000 {
		t.Fatalf("baseline %+v", b)
	}
	// The first fix compares with 2000..5000 and 9000: median 4000.
	if b := itemByID(t, s, Query{}, fixes[0]).Baseline; b == nil || b.Tasks != 5 || b.MedianUSDNanos != 4000 {
		t.Fatalf("first fix baseline %+v", b)
	}
	// Paging does not change it.
	for offset := range 3 {
		items, err := s.Items(Query{Limit: 4, Offset: offset * 4, Project: "project"})
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items.Items {
			if it.ID == more[0] && (it.Baseline == nil || it.Baseline.MedianUSDNanos != 3000) {
				t.Fatalf("page %d baseline %+v", offset, it.Baseline)
			}
		}
	}
}

func TestBaselineSkipsTasksWithNoPricedCost(t *testing.T) {
	s, status := enabledStore(t)
	typicalTasks(t, s, status.Epoch, "free", "project", "docs", 5, 0, 0)
	late := typicalTasks(t, s, status.Epoch, "late", "project", "docs", 1, 500, 0)
	if b := itemByID(t, s, Query{}, late[0]).Baseline; b != nil {
		t.Fatalf("baseline from unpriced tasks: %+v", b)
	}
}

// Usage folded into daily aggregates keeps its cost and its labelled
// activity, and the split still sums.
func TestFoldedTaskUsageKeepsItsActivity(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	var ids []string
	for d := range 10 {
		o := observation(status.Epoch, fmt.Sprint("fold-", d))
		o.SourceTime = retentionNow.AddDate(0, 0, -d)
		o.Estimate = &Money{Currency: "USD", Nanos: 100, Source: "test_rate"}
		if err := recordAt(s, o); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, o.ID)
	}
	item := taskOf(t, s, "task", "project", "feature", "rework", ids...)
	before := itemByID(t, s, Query{}, item).Effort
	if activityCost(before, "rework") != 1000 {
		t.Fatalf("before folding %+v", before)
	}
	if err := s.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	after := itemByID(t, s, Query{}, item).Effort
	// Aggregates keep the labelled activity now, so folding moves nothing to
	// unlabelled (it used to move every folded unit there).
	if activityCost(after, "unlabelled") != 0 || activityCost(after, "rework") != 1000 || after.LabelledUSDNanos != 1000 || after.UnlabelledUSDNanos != 0 {
		t.Fatalf("after folding %+v", after)
	}
	sum, err := s.Summary(Query{GroupBy: "activity"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(sum.Groups)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"key":"`+AggregatedGroup+`"`) || !strings.Contains(string(raw), `"key":"rework"`) {
		t.Fatalf("summary groups after folding %s", raw)
	}
}

// A task priced at exactly zero says nothing about typical cost.
func TestBaselineSkipsTasksPricedAtZero(t *testing.T) {
	s, status := enabledStore(t)
	for i := range 5 {
		o := observation(status.Epoch, fmt.Sprint("zero-", i))
		o.Estimate = &Money{Currency: "USD", Nanos: 0, Source: "test_rate"}
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
		taskOf(t, s, fmt.Sprint("zero-task-", i), "project", "docs", "document", o.ID)
	}
	late := typicalTasks(t, s, status.Epoch, "late", "project", "docs", 1, 500, 0)
	if b := itemByID(t, s, Query{}, late[0]).Baseline; b != nil {
		t.Fatalf("baseline from zero-cost tasks: %+v", b)
	}
}
