package finops

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

var retentionNow = time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)

// retentionStore is a materialised UTC store at retentionNow.
func retentionStore(t *testing.T, home string, days int) (*Store, Status) {
	t.Helper()
	s, err := Open(home, WithRetention(days, 400))
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return retentionNow }
	status, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	zone := "UTC"
	status, err = s.Configure(SettingsRequest{OperationID: fmt.Sprint("zone-", days), Epoch: status.Epoch, ExpectedRevision: status.Revision, Timezone: &zone})
	if err != nil {
		t.Fatal(err)
	}
	return s, status
}

// recordAt records o as live capture would have: with the store's clock at
// the observation's own time, before it aged out of retention.
func recordAt(s *Store, o Observation) error {
	clock := s.now
	defer func() { s.now = clock }()
	s.now = func() time.Time { return o.SourceTime }
	return s.Record(o)
}

// seedUsage records `days` days of varied usage ending at retentionNow and
// allocates every tenth unit (all in project alpha) to one "feature" work
// item. It returns that item.
func seedUsage(t *testing.T, s *Store, status Status, days int) string {
	t.Helper()
	var allocated []string
	for d := 0; d < days; d++ {
		o := observation(status.Epoch, fmt.Sprint("unit-", d))
		o.SourceTime = retentionNow.AddDate(0, 0, -d).Add(-time.Duration(d%5) * time.Hour)
		o.Project = []string{"alpha", "beta"}[d%2]
		o.Checkout = "/work/" + o.Project
		o.Model = []string{"model-a", "model-b", "model-c"}[d%3]
		o.SessionID = fmt.Sprint("session-", d%4)
		switch d % 7 {
		case 1:
			o.Purpose = "openbox_analysis"
		case 2:
			o.Granularity = "session"
		case 3:
			o.Overlap = "hook_model_overlap_unresolved"
		case 4:
			o.CacheSemantics = "" // cache counters with unknown semantics: total unknown
		}
		if d%2 == 0 {
			o.Estimate = &Money{Currency: "USD", Nanos: int64(1000 + d), Source: "test_rate"}
		}
		if d%3 == 0 {
			o.Reported = &Money{Currency: []string{"USD", "EUR"}[d%2], Nanos: int64(500 + d), Source: "provider_reported"}
		}
		if err := recordAt(s, o); err != nil {
			t.Fatal(err)
		}
		if d%10 == 0 {
			allocated = append(allocated, o.ID)
		}
	}
	current, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	feature := "feature"
	created, err := s.Mutate(Mutation{OperationID: "feature", Epoch: current.Epoch, ExpectedRevision: current.Revision, Action: "create", Project: "alpha", Title: title("Invoice export"), Type: &feature, ObservationIDs: allocated})
	if err != nil {
		t.Fatal(err)
	}
	return created.WorkItemID
}

// totalsView is everything a Summary reports about usage, without the
// coverage and raw-detail markers that legitimately change on pruning.
type totalsView struct {
	Inclusive, Coding, Analysis, Unassigned, Uncertain, SessionAggregates Totals
	Groups                                                                []Group
}

func totals(t *testing.T, s *Store, q Query) totalsView {
	t.Helper()
	got, err := s.Summary(q)
	if err != nil {
		t.Fatal(err)
	}
	return totalsView{got.Inclusive, got.Coding, got.Analysis, got.Unassigned, got.Uncertain, got.SessionAggregates, got.Groups}
}

// An aggregated day keeps no time of day, so a period that includes it
// includes it whole; periods here start and end at midnight in the store zone.
func summaryQueries() map[string]Query {
	midnight := retentionNow.Truncate(24 * time.Hour)
	start, end := midnight.AddDate(0, 0, -60), midnight.AddDate(0, 0, -10)
	out := map[string]Query{"all": {}, "old period": {Start: &start, End: &end}, "coding": {Purpose: "coding"}, "analysis": {Purpose: "openbox_analysis"}, "project": {Project: "alpha"}, "model": {Model: "model-b"}, "work type": {WorkType: "feature"}}
	for _, group := range []string{"project", "provider", "model", "work_type", "day", "week", "month"} {
		out["by "+group] = Query{GroupBy: group}
		out["old period by "+group] = Query{Start: &start, End: &end, GroupBy: group}
	}
	return out
}

func snapshot(t *testing.T, s *Store) map[string]totalsView {
	t.Helper()
	out := map[string]totalsView{}
	for name, q := range summaryQueries() {
		out[name] = totals(t, s, q)
	}
	return out
}

func assertSameTotals(t *testing.T, stage string, before, after map[string]totalsView) {
	t.Helper()
	for name, want := range before {
		if got := after[name]; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %s totals changed\nbefore %+v\nafter  %+v", stage, name, want, got)
		}
	}
}

func TestMaintainFoldsExpiredDetailWithoutChangingTotals(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	itemID := seedUsage(t, s, status, 90)
	before := snapshot(t, s)
	itemsBefore, err := s.Items(Query{})
	if err != nil {
		t.Fatal(err)
	}
	for pass := 1; pass <= 2; pass++ {
		if err = s.Maintain(retentionNow); err != nil {
			t.Fatal(err)
		}
		assertSameTotals(t, fmt.Sprint("maintenance pass ", pass), before, snapshot(t, s))
	}
	st, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	if st.Observations >= 90 || st.Observations == 0 {
		t.Fatalf("raw observations = %d; want only the last 7 days kept", st.Observations)
	}
	full, err := s.Summary(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if full.Partial {
		t.Fatal("summarised detail marked the summary partial")
	}
	if full.EarliestAvailable == nil || full.EarliestAvailable.Before(retentionNow.AddDate(0, 0, -7)) {
		t.Fatalf("earliest_available = %v; want the oldest raw detail inside the window", full.EarliestAvailable)
	}
	if full.Projects["alpha"] != "alpha" || full.Projects["beta"] != "beta" {
		t.Fatalf("project labels lost with the raw detail: %+v", full.Projects)
	}
	// Session and activity are not kept for aggregated days: that usage is
	// reported under one named group, and the group sums still balance.
	for _, group := range []string{"session", "activity"} {
		got := totals(t, s, Query{GroupBy: group})
		var sum int
		aggregated := false
		for _, g := range got.Groups {
			sum += g.Totals.Units
			aggregated = aggregated || g.Key == AggregatedGroup && g.Totals.Units > 0
		}
		if !aggregated || sum != before["by project"].sumUnits() {
			t.Fatalf("group by %s: groups %+v; want an %q group and %d units", group, got.Groups, AggregatedGroup, before["by project"].sumUnits())
		}
	}
	itemsAfter, err := s.Items(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(itemTotals(itemsAfter, itemID), itemTotals(itemsBefore, itemID)) {
		t.Fatalf("item totals changed: before %+v after %+v", itemTotals(itemsBefore, itemID), itemTotals(itemsAfter, itemID))
	}
}

func (v totalsView) sumUnits() int {
	n := 0
	for _, g := range v.Groups {
		n += g.Totals.Units
	}
	return n
}

func itemTotals(items Items, id string) [2]Totals {
	for _, item := range items.Items {
		if item.ID == id {
			return [2]Totals{item.Totals, item.WholeItemTotals}
		}
	}
	return [2]Totals{}
}

// An upgraded store kept 90 days under its own retention. Its first
// maintenance under the product window folds every older day, then prunes.
func TestUpgradeFoldsOldRawDaysBeforePruning(t *testing.T) {
	home := t.TempDir()
	s, status := retentionStore(t, home, 90)
	seedUsage(t, s, status, 90)
	if err := s.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Status(); st.Observations != 90 {
		t.Fatalf("90-day retention pruned detail: %d observations", st.Observations)
	}
	before := snapshot(t, s)
	upgraded, err := Open(home, WithRetention(7, 400))
	if err != nil {
		t.Fatal(err)
	}
	if err = upgraded.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	assertSameTotals(t, "after upgrade", before, snapshot(t, upgraded))
	st, err := upgraded.Status()
	if err != nil || st.Settings.RetentionDays != 7 || st.Observations > 8 {
		t.Fatalf("status %+v %v; want product retention 7 and only recent detail", st, err)
	}
}

func TestRetentionFollowsThePassedInWindow(t *testing.T) {
	home := t.TempDir()
	s, status := retentionStore(t, home, 30)
	for _, age := range []int{10, 20} {
		o := observation(status.Epoch, fmt.Sprint("age-", age))
		o.SourceTime = retentionNow.AddDate(0, 0, -age)
		if err := recordAt(s, o); err != nil {
			t.Fatal(err)
		}
	}
	before := totals(t, s, Query{})
	prompt := func(store *Store, id string) error {
		return store.EnqueueCollection(CollectionRequest{ID: id, Kind: "observation", Epoch: status.Epoch, Provider: "claude-code", SessionID: "session", Observation: &Observation{Epoch: status.Epoch}, ObservedAt: retentionNow.AddDate(0, 0, -10)})
	}
	if err := prompt(s, "within-30"); err != nil {
		t.Fatalf("30-day window refused a 10-day-old descriptor: %v", err)
	}
	if err := s.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Status(); st.Observations != 2 || st.Settings.RetentionDays != 30 {
		t.Fatalf("30-day window: %+v; want both observations kept", st)
	}
	short, err := Open(home, WithRetention(7, 400))
	if err != nil {
		t.Fatal(err)
	}
	short.now = func() time.Time { return retentionNow }
	if err = prompt(short, "outside-7"); !errors.Is(err, ErrEpoch) {
		t.Fatalf("7-day window accepted a 10-day-old descriptor: %v", err)
	}
	if err = short.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	if st, _ := short.Status(); st.Observations != 0 || st.Settings.RetentionDays != 7 {
		t.Fatalf("7-day window: %+v; want both observations pruned", st)
	}
	if got := totals(t, short, Query{}); !reflect.DeepEqual(got, before) {
		t.Fatalf("pruned totals changed: before %+v after %+v", before, got)
	}
}

func TestAggregatesOlderThanTheirWindowAreDropped(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	for _, age := range []int{10, 300} {
		o := observation(status.Epoch, fmt.Sprint("age-", age))
		o.SourceTime = retentionNow.AddDate(0, 0, -age)
		if err := recordAt(s, o); err != nil {
			t.Fatal(err)
		}
	}
	assertProjectionMatchesRebuild(t, s)
	if err := s.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, s); got.Coding.Units != 2 || got.Partial {
		t.Fatalf("folded summary %+v; want 2 units, not partial", got.Coding)
	}
	assertProjectionMatchesRebuild(t, s)
	// 150 days on, the 300-day-old day is past 400 days; the other is not.
	later := retentionNow.AddDate(0, 0, 150)
	if err := s.Maintain(later); err != nil {
		t.Fatal(err)
	}
	assertProjectionMatchesRebuild(t, s)
	got := summary(t, s)
	if got.Coding.Units != 1 || !got.Partial {
		t.Fatalf("after aggregate expiry: units=%d partial=%t; want 1, true", got.Coding.Units, got.Partial)
	}
	if err := s.withLock(func() error {
		st, err := s.loadState(0)
		if err == nil && len(st.Aggregates) != 1 {
			t.Fatalf("aggregates = %d; want 1", len(st.Aggregates))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAggregatedWorkKeepsItsItemLabels(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	o := observation(status.Epoch, "old-work")
	o.SourceTime = retentionNow.AddDate(0, 0, -30)
	if err := recordAt(s, o); err != nil {
		t.Fatal(err)
	}
	current, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	orphan, err := s.Mutate(Mutation{OperationID: "orphan", Epoch: status.Epoch, ExpectedRevision: current.Revision, Action: "create", Project: "project", Title: title("Unreferenced label")})
	if err != nil {
		t.Fatal(err)
	}
	feature := "feature"
	created, err := s.Mutate(Mutation{OperationID: "item", Epoch: status.Epoch, ExpectedRevision: orphan.Revision, Action: "create", Project: "project", Title: title("Invoice export"), Type: &feature, ObservationIDs: []string{o.ID}})
	if err != nil {
		t.Fatal(err)
	}
	later := retentionNow.AddDate(0, 0, 30)
	s.now = func() time.Time { return later }
	if err = s.Maintain(later); err != nil {
		t.Fatal(err)
	}
	start, end := retentionNow.AddDate(0, 0, -31), retentionNow.AddDate(0, 0, -29)
	for name, q := range map[string]Query{"all": {}, "period": {Start: &start, End: &end}, "work type": {WorkType: "feature"}} {
		items, err := s.Items(q)
		if err != nil {
			t.Fatal(err)
		}
		var found *ItemSummary
		for i := range items.Items {
			if items.Items[i].ID == created.WorkItemID {
				found = &items.Items[i]
			}
		}
		if found == nil || found.Title != "Invoice export" || found.Type != "feature" || found.Project != "project" || found.Totals.Units != 1 || found.WholeItemTotals.Units != 1 || !reflect.DeepEqual(found.Providers, []string{"claude-code"}) {
			t.Fatalf("%s: aggregated item = %+v", name, found)
		}
	}
	byType := totals(t, s, Query{GroupBy: "work_type"})
	if len(byType.Groups) != 1 || byType.Groups[0].Key != "feature" || byType.Groups[0].Totals.Units != 1 {
		t.Fatalf("work type groups = %+v", byType.Groups)
	}
	if err = s.withLock(func() error {
		st, err := s.loadState(0)
		if err == nil && st.Items[orphan.WorkItemID].Title != "Expired work item" {
			t.Fatalf("unreferenced label kept: %+v", st.Items[orphan.WorkItemID])
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestClearRemovesAggregates(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	o := observation(status.Epoch, "old")
	o.SourceTime = retentionNow.AddDate(0, 0, -30)
	if err := recordAt(s, o); err != nil {
		t.Fatal(err)
	}
	if err := s.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	current, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Configure(SettingsRequest{OperationID: "clear", Epoch: current.Epoch, ExpectedRevision: current.Revision, Clear: true}); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, s); got.Coding.Units != 0 {
		t.Fatalf("cleared store still reports %d units", got.Coding.Units)
	}
	if err = s.withLock(func() error {
		st, err := s.loadState(0)
		if err == nil && len(st.Aggregates) != 0 {
			t.Fatalf("clear kept %d aggregates", len(st.Aggregates))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStatusReportsAlwaysOnAndTheProductRetention(t *testing.T) {
	home := t.TempDir()
	s, status := retentionStore(t, home, 30)
	if !status.Settings.Enabled || !status.Settings.Suggestions || status.Settings.RetentionDays != 30 {
		t.Fatalf("settings = %+v", status.Settings)
	}
	other, err := Open(home, WithRetention(14, 400))
	if err != nil {
		t.Fatal(err)
	}
	if st, err := other.Status(); err != nil || st.Settings.RetentionDays != 14 {
		t.Fatalf("status retention = %+v %v; want the window passed to Open", st.Settings, err)
	}
	_ = s
	for _, bad := range [][2]int{{0, 400}, {3651, 4000}, {30, 0}} {
		if _, err := Open(home, WithRetention(bad[0], bad[1])); !errors.Is(err, ErrInvalid) {
			t.Fatalf("WithRetention(%d, %d) accepted", bad[0], bad[1])
		}
	}
}
