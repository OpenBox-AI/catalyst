package finops

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// Merging an item after its usage was folded moves the aggregated usage too.
func TestMergeAfterFoldKeepsItemTotals(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	old := observation(status.Epoch, "old-unit")
	old.SourceTime = retentionNow.AddDate(0, 0, -20)
	if err := recordAt(s, old); err != nil {
		t.Fatal(err)
	}
	recent := observation(status.Epoch, "recent-unit")
	recent.SourceTime = retentionNow.AddDate(0, 0, -1)
	if err := s.Record(recent); err != nil {
		t.Fatal(err)
	}
	cur, _ := s.Status()
	feature := "feature"
	a, err := s.Mutate(Mutation{OperationID: "a", Epoch: cur.Epoch, ExpectedRevision: cur.Revision, Action: "create", Project: "project", Title: title("A"), Type: &feature, ObservationIDs: []string{"old-unit"}})
	if err != nil {
		t.Fatal(err)
	}
	assertProjectionMatchesRebuild(t, s)
	cur, _ = s.Status()
	b, err := s.Mutate(Mutation{OperationID: "b", Epoch: cur.Epoch, ExpectedRevision: cur.Revision, Action: "create", Project: "project", Title: title("B"), Type: &feature, ObservationIDs: []string{"recent-unit"}})
	if err != nil {
		t.Fatal(err)
	}
	assertProjectionMatchesRebuild(t, s)
	if err = s.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	assertProjectionMatchesRebuild(t, s)
	cur, _ = s.Status()
	if _, err = s.Mutate(Mutation{OperationID: "merge", Epoch: cur.Epoch, ExpectedRevision: cur.Revision, Action: "merge", WorkItemID: a.WorkItemID, TargetID: b.WorkItemID}); err != nil {
		t.Fatal(err)
	}
	assertProjectionMatchesRebuild(t, s)
	items, err := s.Items(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if got := itemTotals(items, b.WorkItemID); got[0].Units != 2 || got[1].Units != 2 {
		t.Fatalf("merged item units = %d/%d; want 2 (1 aggregated + 1 raw)", got[0].Units, got[1].Units)
	}
	receipt, err := s.Receipt(Query{WorkItemID: a.WorkItemID})
	if err != nil || receipt.Summary.Coding.Units != 2 {
		t.Fatalf("receipt through the merged alias = %+v %v; want 2 units", receipt.Summary.Coding, err)
	}
}

// Call detail must not fold before the turn rollup it makes uncertain, or the
// surviving rollup would be counted as additive usage.
func TestPartialFoldDoesNotPromoteRollup(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	for i, id := range []string{"call-1", "call-2"} {
		o := observation(status.Epoch, id)
		o.TurnID = "t1"
		o.SourceTime = retentionNow.AddDate(0, 0, -7).Add(-time.Duration(10-i) * time.Minute)
		if err := recordAt(s, o); err != nil {
			t.Fatal(err)
		}
	}
	turn := observation(status.Epoch, "turn-1")
	turn.Granularity = "turn"
	turn.TurnID = "t1"
	turn.SourceTime = retentionNow.AddDate(0, 0, -7).Add(5 * time.Minute)
	if err := recordAt(s, turn); err != nil {
		t.Fatal(err)
	}
	before := summary(t, s)
	if before.Coding.Units != 2 || before.Uncertain.Units != 1 {
		t.Fatalf("fixture: coding=%d uncertain=%d; want 2 and 1", before.Coding.Units, before.Uncertain.Units)
	}
	for _, at := range []time.Time{retentionNow, retentionNow.Add(time.Hour)} {
		if err := s.Maintain(at); err != nil {
			t.Fatal(err)
		}
		got := summary(t, s)
		if got.Coding.Units != before.Coding.Units || got.Uncertain.Units != before.Uncertain.Units {
			t.Fatalf("maintenance at %v: coding=%d uncertain=%d; want %d and %d", at, got.Coding.Units, got.Uncertain.Units, before.Coding.Units, before.Uncertain.Units)
		}
	}
	if st, _ := s.Status(); st.Observations != 0 {
		t.Fatalf("scope not folded once all of it expired: %d raw observations", st.Observations)
	}
}

// A later revision of a unit whose earlier revision was folded is older than
// retention and is dropped rather than counted a second time.
func TestLateRevisionOfFoldedUnitIsNotCountedTwice(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	first := observation(status.Epoch, "rev-1")
	first.CanonicalID = "canon"
	first.MeasurementRevision = 1
	first.SourceTime = retentionNow.AddDate(0, 0, -8)
	if err := recordAt(s, first); err != nil {
		t.Fatal(err)
	}
	before := summary(t, s)
	if err := s.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	second := first
	second.ID = "rev-2"
	second.MeasurementRevision = 2
	if err := s.Record(second); err != nil {
		t.Fatalf("late revision refused: %v", err)
	}
	cur, _ := s.Status()
	if err := s.UpdateSource(SourceUpdate{Epoch: cur.Epoch, Key: "source", Cursor: []byte(`{}`), Observations: []Observation{{ID: "rev-3", Epoch: cur.Epoch, Provider: first.Provider, Project: first.Project, SessionID: first.SessionID, SourceID: first.SourceID, CanonicalID: "canon", MeasurementRevision: 3, Lane: first.Lane, Granularity: "call", Model: first.Model, SourceTime: first.SourceTime, Raw: first.Raw, CacheSemantics: first.CacheSemantics, Evidence: first.Evidence}}}); err != nil {
		t.Fatal(err)
	}
	if after := summary(t, s); after.Coding.Units != before.Coding.Units {
		t.Fatalf("late revision double counted: before=%d after=%d", before.Coding.Units, after.Coding.Units)
	}
	if st, _ := s.Status(); st.Observations != 0 {
		t.Fatalf("late revisions stored raw: %d observations", st.Observations)
	}
}

// Any retention the product accepts opens the ledger, and aggregates are kept
// at least as long as raw detail.
func TestLongRetentionOpensAndKeepsAggregatesAsLongAsDetail(t *testing.T) {
	for _, windows := range [][2]int{{500, 400}, {500, 500}} {
		home := t.TempDir()
		if _, err := Open(home, WithRetention(windows[0], windows[1])); err != nil {
			t.Fatalf("WithRetention(%d, %d): %v", windows[0], windows[1], err)
		}
		s, status := retentionStore(t, home, 7)
		o := observation(status.Epoch, "old")
		o.SourceTime = retentionNow.AddDate(0, 0, -30)
		if err := recordAt(s, o); err != nil {
			t.Fatal(err)
		}
		long, err := Open(home, WithRetention(windows[0], windows[1]))
		if err != nil {
			t.Fatal(err)
		}
		long.now = s.now
		// Folded under a short window, then kept under the long one until the
		// whole day is older than the effective aggregate window (500 days).
		if err = s.Maintain(retentionNow); err != nil {
			t.Fatal(err)
		}
		for _, check := range []struct {
			at   time.Time
			want int
		}{{retentionNow.AddDate(0, 0, 450), 1}, {retentionNow.AddDate(0, 0, 472), 0}} {
			if err = long.Maintain(check.at); err != nil {
				t.Fatal(err)
			}
			if got := summary(t, long); got.Coding.Units != check.want {
				t.Fatalf("windows %v at +%v: units=%d want %d", windows, check.at.Sub(retentionNow), got.Coding.Units, check.want)
			}
		}
	}
}

// Codex records every delta as a window carrying its own window and turn IDs,
// so a thread in daily use still folds day by day.
func TestActiveCodexSessionFoldsWindowsPastRetention(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	for d := 0; d < 30; d++ {
		o := observation(status.Epoch, fmt.Sprint("w-", d))
		o.Provider = "codex"
		o.Granularity = "window"
		o.WindowID = fmt.Sprint(d, ":", d+1)
		o.TurnID = fmt.Sprint("turn-", d)
		o.CacheSemantics = "subset"
		o.SourceTime = retentionNow.AddDate(0, 0, -d).Add(-time.Minute)
		if err := recordAt(s, o); err != nil {
			t.Fatal(err)
		}
	}
	before := summary(t, s)
	if err := s.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	// Windows 0-6 days old stay raw; the 7-day-old one is a minute past the
	// cutoff and folds with the rest.
	if st, _ := s.Status(); st.Observations != 7 {
		t.Fatalf("raw observations = %d; want the 7 inside the 7-day window", st.Observations)
	}
	if after := summary(t, s); after.Coding.Units != before.Coding.Units || after.Uncertain.Units != before.Uncertain.Units {
		t.Fatalf("totals changed: before %+v after %+v", before.Coding, after.Coding)
	}
}

// An old turn whose calls are all old folds even though the session has a
// call today; only the rollup's own turn holds it.
func TestActiveSessionFoldsOldTurnsWithTheirCalls(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	add := func(id, granularity, turn string, at time.Time) {
		o := observation(status.Epoch, id)
		o.Granularity = granularity
		o.TurnID = turn
		o.SourceTime = at
		if err := recordAt(s, o); err != nil {
			t.Fatal(err)
		}
	}
	add("old-call", "call", "t-old", retentionNow.AddDate(0, 0, -30))
	add("old-turn", "turn", "t-old", retentionNow.AddDate(0, 0, -30).Add(time.Minute))
	add("new-call", "call", "t-new", retentionNow.Add(-time.Hour))
	before := summary(t, s)
	if err := s.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Status(); st.Observations != 1 {
		t.Fatalf("raw observations = %d; want only today's call", st.Observations)
	}
	if after := summary(t, s); after.Coding.Units != before.Coding.Units || after.Uncertain.Units != before.Uncertain.Units {
		t.Fatalf("totals changed: before coding=%d uncertain=%d after coding=%d uncertain=%d", before.Coding.Units, before.Uncertain.Units, after.Coding.Units, after.Uncertain.Units)
	}
}

// A source time in the future ages from when it was recorded, so it cannot
// hold its unit, or the rollup group it joins, past retention.
func TestFutureDatedObservationCannotPinRetention(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	recordedAt := retentionNow.AddDate(0, 0, -10)
	call := observation(status.Epoch, "call")
	call.TurnID = "t"
	call.SourceTime = recordedAt
	turn := observation(status.Epoch, "future-turn")
	turn.Granularity = "turn"
	turn.TurnID = "t"
	turn.SourceTime = retentionNow.AddDate(1, 0, 0)
	for _, o := range []Observation{call, turn} {
		s.now = func() time.Time { return recordedAt }
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	s.now = func() time.Time { return retentionNow }
	before := summary(t, s)
	if err := s.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Status(); st.Observations != 0 {
		t.Fatalf("future-dated rollup held %d observations past retention", st.Observations)
	}
	if after := summary(t, s); after.Coding.Units != before.Coding.Units || after.Uncertain.Units != before.Uncertain.Units {
		t.Fatalf("totals changed: before %+v after %+v", before.Coding, after.Coding)
	}
}

// Usage that arrives after it aged out is dropped, and the ledger says so.
func TestAgedOutUsageMarksTheLedgerPartial(t *testing.T) {
	for _, path := range []string{"record", "source update"} {
		t.Run(path, func(t *testing.T) {
			s, status := retentionStore(t, t.TempDir(), 7)
			if got := summary(t, s); got.Partial {
				t.Fatal("fresh ledger already partial")
			}
			late := observation(status.Epoch, "late")
			late.SourceTime = retentionNow.AddDate(0, 0, -8)
			var err error
			if path == "record" {
				err = s.Record(late)
			} else {
				err = s.UpdateSource(SourceUpdate{Epoch: status.Epoch, Key: "source", Cursor: []byte(`{}`), Observations: []Observation{late}})
			}
			if err != nil {
				t.Fatal(err)
			}
			got := summary(t, s)
			if got.Coding.Units != 0 || !got.Partial {
				t.Fatalf("units=%d partial=%t; want the late row dropped and the ledger partial", got.Coding.Units, got.Partial)
			}
			if st, err := s.Status(); err != nil || !st.Partial {
				t.Fatalf("status partial=%t %v", st.Partial, err)
			}
		})
	}
}

// A source time running ahead of its recording beyond the tolerance takes the
// recorded time and becomes uncertain, so the time that folds a row is the
// time the retention drop checks. Either way, a later revision of the folded
// unit (a new row the ledger cannot dedupe) never adds to coding or inclusive
// totals: within the tolerance it is dropped as aged out, beyond it the
// re-stamped copy is only uncertain.
func TestSkewedSourceTimeIsClampedAndNeverCountedTwice(t *testing.T) {
	for _, skew := range []time.Duration{time.Hour, 24 * 365 * time.Hour} {
		t.Run(skew.String(), func(t *testing.T) {
			s, status := retentionStore(t, t.TempDir(), 7)
			recorded := retentionNow.AddDate(0, 0, -8)
			o := observation(status.Epoch, "skewed")
			o.CanonicalID = "skewed-unit"
			o.MeasurementRevision = 1
			o.SourceTime = recorded.Add(skew)
			s.now = func() time.Time { return recorded }
			if err := s.Record(o); err != nil {
				t.Fatal(err)
			}
			s.now = func() time.Time { return retentionNow }
			receipt, err := s.Receipt(Query{})
			if err != nil || len(receipt.Units) != 1 {
				t.Fatalf("receipt %+v %v", receipt.Units, err)
			}
			stored := receipt.Units[0]
			clamped := skew > sourceTimeTolerance
			if clamped != stored.SourceTime.Equal(recorded) || clamped != slices.Contains(stored.Issues, "source_time_after_recording") || clamped != (stored.Accounting == "uncertain") {
				t.Fatalf("skew %v stored as time=%v issues=%v accounting=%s", skew, stored.SourceTime, stored.Issues, stored.Accounting)
			}
			before := summary(t, s)
			if err = s.Maintain(retentionNow); err != nil {
				t.Fatal(err)
			}
			if st, _ := s.Status(); st.Observations != 0 {
				t.Fatalf("skewed row not folded: %d raw observations", st.Observations)
			}
			revision := o
			revision.ID = "skewed-revision"
			revision.MeasurementRevision = 2
			revision.ObservedAt = time.Time{}
			if err = s.Record(revision); err != nil {
				t.Fatal(err)
			}
			after := summary(t, s)
			if after.Coding.Units != before.Coding.Units || after.Inclusive.Units != before.Inclusive.Units {
				t.Fatalf("revision counted again: coding %d -> %d, inclusive %d -> %d", before.Coding.Units, after.Coding.Units, before.Inclusive.Units, after.Inclusive.Units)
			}
		})
	}
}

// Both ingest paths stamp alike, at the tolerance boundary.
func TestSourceUpdateStampsSkewAtTheToleranceBoundary(t *testing.T) {
	for _, path := range []string{"record", "source update"} {
		for _, skew := range []time.Duration{59 * time.Minute, 61 * time.Minute} {
			t.Run(fmt.Sprint(path, "/", skew), func(t *testing.T) {
				s, status := retentionStore(t, t.TempDir(), 7)
				o := observation(status.Epoch, "skewed")
				o.ObservedAt = retentionNow.Add(-2 * time.Hour)
				o.SourceTime = o.ObservedAt.Add(skew)
				var err error
				if path == "record" {
					err = s.Record(o)
				} else {
					err = s.UpdateSource(SourceUpdate{Epoch: status.Epoch, Key: "source", Cursor: []byte(`{}`), Observations: []Observation{o}})
				}
				if err != nil {
					t.Fatal(err)
				}
				receipt, err := s.Receipt(Query{})
				if err != nil || len(receipt.Units) != 1 {
					t.Fatal(receipt.Units, err)
				}
				u := receipt.Units[0]
				clamped := skew > sourceTimeTolerance
				if clamped != (u.Accounting == "uncertain") || clamped != u.SourceTime.Equal(o.ObservedAt) || clamped != slices.Contains(u.Issues, "source_time_after_recording") {
					t.Fatalf("skew %v stored as time=%v accounting=%s issues=%v", skew, u.SourceTime, u.Accounting, u.Issues)
				}
			})
		}
	}
}

// A recorded time from a clock that was ahead and has since been corrected is
// bounded by the store's clock, so neither it nor the source time it vouches
// for can date a row into the future.
func TestRecordedTimeIsBoundedByTheStoreClock(t *testing.T) {
	for _, path := range []string{"record", "source update", "collection"} {
		t.Run(path, func(t *testing.T) {
			s, status := retentionStore(t, t.TempDir(), 7)
			ahead := retentionNow.AddDate(0, 1, 0)
			latest := retentionNow.Add(sourceTimeTolerance)
			o := observation(status.Epoch, "ahead")
			o.ObservedAt, o.SourceTime = ahead, ahead
			var err error
			switch path {
			case "record":
				err = s.Record(o)
			case "source update":
				err = s.UpdateSource(SourceUpdate{Epoch: status.Epoch, Key: "source", Cursor: []byte(`{}`), Observations: []Observation{o}})
			case "collection":
				err = s.EnqueueCollection(CollectionRequest{ID: "ahead", Kind: "observation", Epoch: status.Epoch, Provider: "claude-code", SessionID: "session", Observation: &o, ObservedAt: ahead})
			}
			if err != nil {
				t.Fatal(err)
			}
			if path == "collection" {
				pending, err := s.PendingCollections(status.Epoch, 10)
				if err != nil || len(pending) != 1 || !pending[0].ObservedAt.Equal(latest) {
					t.Fatalf("descriptor time = %+v %v; want %v", pending, err, latest)
				}
				return
			}
			receipt, err := s.Receipt(Query{})
			if err != nil || len(receipt.Units) != 1 {
				t.Fatal(receipt.Units, err)
			}
			if u := receipt.Units[0]; !u.ObservedAt.Equal(latest) || !u.SourceTime.Equal(latest) || u.Accounting != "uncertain" {
				t.Fatalf("row stored as observed=%v source=%v accounting=%s; want both %v, uncertain", u.ObservedAt, u.SourceTime, u.Accounting, latest)
			}
		})
	}
}

// A ledger written before ingest stamping can hold a row dated far ahead of
// its recording. It ages from its recording, so it folds on time and cannot
// hold the calls it overlaps back with it.
func TestUnstampedLegacyFutureRowFoldsByItsRecordedTime(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	recorded := retentionNow.AddDate(0, 0, -10)
	call := observation(status.Epoch, "call")
	call.TurnID = "t"
	call.SourceTime = recorded
	if err := recordAt(s, call); err != nil {
		t.Fatal(err)
	}
	legacy := observation(status.Epoch, "legacy-turn")
	legacy.Granularity = "turn"
	legacy.TurnID = "t"
	legacy.ObservedAt = recorded
	legacy.SourceTime = retentionNow.AddDate(1, 0, 0)
	legacy, err := Normalize(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.withLock(func() error {
		st, e := s.loadState(0)
		if e != nil {
			return e
		}
		st.Observations[legacy.ID] = legacy
		st.Head.Control.Observations = len(st.Observations)
		return writeLegacyCheckpoint(s, st)
	}); err != nil {
		t.Fatal(err)
	}
	before := summary(t, s)
	if before.Coding.Units != 1 || before.Uncertain.Units != 1 {
		t.Fatalf("fixture: coding=%d uncertain=%d; want 1 and 1", before.Coding.Units, before.Uncertain.Units)
	}
	if err = s.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Status(); st.Observations != 0 {
		t.Fatalf("legacy future-dated row held %d observations past retention", st.Observations)
	}
	if after := summary(t, s); after.Coding.Units != before.Coding.Units || after.Uncertain.Units != before.Uncertain.Units {
		t.Fatalf("totals changed: before %+v after %+v", before.Coding, after.Coding)
	}
}

// A row with no source time is current usage: it takes its recorded time
// rather than being dropped as aged out.
func TestMissingSourceTimeTakesTheRecordedTime(t *testing.T) {
	for _, path := range []string{"record", "source update"} {
		t.Run(path, func(t *testing.T) {
			s, status := retentionStore(t, t.TempDir(), 7)
			o := observation(status.Epoch, "untimed")
			o.SourceTime = time.Time{}
			var err error
			if path == "record" {
				err = s.Record(o)
			} else {
				err = s.UpdateSource(SourceUpdate{Epoch: status.Epoch, Key: "source", Cursor: []byte(`{}`), Observations: []Observation{o}})
			}
			if err != nil {
				t.Fatal(err)
			}
			got := summary(t, s)
			if got.Coding.Units != 1 || got.Partial {
				t.Fatalf("untimed row: units=%d partial=%t; want it recorded", got.Coding.Units, got.Partial)
			}
			receipt, err := s.Receipt(Query{})
			if err != nil || len(receipt.Units) != 1 || !receipt.Units[0].SourceTime.Equal(retentionNow) || !slices.Contains(receipt.Units[0].Issues, "source_time_unreported") {
				t.Fatalf("untimed row stored as %+v %v", receipt.Units, err)
			}
		})
	}
}

// Only a rollup that could count holds call detail back. An ID-less rollup
// that is uncertain on its own holds nothing; a countable one still holds
// every call in its scope.
func TestOnlyCountableRollupsHoldCallDetail(t *testing.T) {
	for _, countable := range []bool{false, true} {
		t.Run(fmt.Sprint("countable=", countable), func(t *testing.T) {
			s, status := retentionStore(t, t.TempDir(), 7)
			r := observation(status.Epoch, "idless-turn")
			r.Granularity = "turn"
			if !countable {
				r.Overlap = "hook_model_overlap_unresolved"
			}
			r.SourceTime = retentionNow.AddDate(0, 0, -29)
			if err := recordAt(s, r); err != nil {
				t.Fatal(err)
			}
			for d := 0; d < 30; d++ {
				o := observation(status.Epoch, fmt.Sprint("c-", d))
				o.TurnID = fmt.Sprint("t-", d)
				o.SourceTime = retentionNow.AddDate(0, 0, -d).Add(-time.Minute)
				if err := recordAt(s, o); err != nil {
					t.Fatal(err)
				}
			}
			before := summary(t, s)
			if err := s.Maintain(retentionNow); err != nil {
				t.Fatal(err)
			}
			want := 7
			if countable {
				want = 31
			}
			if st, _ := s.Status(); st.Observations != want {
				t.Fatalf("raw observations = %d; want %d", st.Observations, want)
			}
			if after := summary(t, s); after.Coding.Units != before.Coding.Units || after.Uncertain.Units != before.Uncertain.Units {
				t.Fatalf("totals changed: coding %d -> %d, uncertain %d -> %d", before.Coding.Units, after.Coding.Units, before.Uncertain.Units, after.Uncertain.Units)
			}
		})
	}
}
