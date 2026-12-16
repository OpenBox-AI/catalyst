package finops

import (
	"path/filepath"
	"testing"
	"time"
)

// The re-reading cost is the part of an estimate spent reading cached
// context back. It is recorded beside the total when the total is computed,
// because the rates behind it disappear when a newer price list replaces them.

func cacheReadRate() Rate {
	r := Rate{Version: "fixture-v1", Provider: "claude-code", Model: "known", EffectiveAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), Source: "https://example.test/verified-pricing", Currency: "USD", InputNanosPerToken: 4000, OutputNanosPerToken: 20000}
	prices := []int64{200, 5000}
	for i, dst := range []**int64{&r.CacheReadNanosPerToken, &r.CacheWriteNanosPerToken} {
		*dst = &prices[i]
	}
	return r
}

func TestEstimateRecordsTheCacheReadPart(t *testing.T) {
	rate := cacheReadRate()
	for _, semantics := range []string{"separate", "subset"} {
		o := Observation{Provider: "claude-code", Model: "known", SourceTime: rate.EffectiveAt.Add(time.Hour), CacheSemantics: semantics,
			Tokens: Tokens{Input: Ptr(10), Output: Ptr(4), CacheRead: Ptr(3), CacheWrite: Ptr(2)}}
		if semantics == "subset" {
			o.Tokens.CacheWrite = nil
		}
		got := Estimate(o, []Rate{rate})
		if got == nil || got.CacheReadNanos == nil {
			t.Fatalf("%s: no cache-read part in %+v", semantics, got)
		}
		if *got.CacheReadNanos != 3*200 || *got.CacheReadNanos > got.Nanos {
			t.Fatalf("%s: cache-read part %d of %d", semantics, *got.CacheReadNanos, got.Nanos)
		}
	}
}

func TestRecordedUsageCarriesTheCacheReadCostIntoEveryTotal(t *testing.T) {
	s, status := enabledStore(t)
	if err := s.AddRates([]Rate{cacheReadRate()}); err != nil {
		t.Fatal(err)
	}
	o := observation(status.Epoch, "priced")
	o.Model = "known"
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	if e := estimateOf(t, s, "priced"); e == nil || e.CacheReadNanos == nil || *e.CacheReadNanos != 600 {
		t.Fatalf("stored estimate %+v", e)
	}
	item := workItem(t, s, "task", "priced")
	got := summary(t, s).Coding
	if got.EstimatedCacheReadUSDNanos != 600 || got.SplitUnrecordedUnits != 0 || got.SplitRecordedUSDNanos != got.EstimatedUSDNanos {
		t.Fatalf("summary totals %+v", got)
	}
	items, err := s.Items(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(items.Items) != 1 || items.Items[0].Totals.EstimatedCacheReadUSDNanos != 600 || items.Items[0].WholeItemTotals.EstimatedCacheReadUSDNanos != 600 {
		t.Fatalf("item totals %+v", items.Items)
	}
	receipt, err := s.Receipt(Query{WorkItemID: item})
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Summary.Coding.EstimatedCacheReadUSDNanos != 600 {
		t.Fatalf("receipt totals %+v", receipt.Summary.Coding)
	}
}

func TestUsageWithoutCachedContextHasAZeroCacheReadCost(t *testing.T) {
	s, status := enabledStore(t)
	o := observation(status.Epoch, "unpriced-no-cache")
	o.Raw.CacheRead = Ptr(0)
	o.Estimate = &Money{Currency: "USD", Nanos: 900, Source: "test_rate"}
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	got := summary(t, s).Coding
	if got.EstimatedCacheReadUSDNanos != 0 || got.SplitUnrecordedUnits != 0 || got.SplitRecordedUSDNanos != 900 {
		t.Fatalf("a call that read no cached context counts as unrecorded: %+v", got)
	}
}

// An estimate written before the part was recorded is filled while the
// projection is built, but only while the rate it was computed with is
// still in use; otherwise it stays in the total and out of the share.
func TestOldEstimatesAreFilledOnlyWhileTheirRateIsInUse(t *testing.T) {
	s, status := enabledStore(t)
	for _, id := range []string{"filled", "stale"} {
		o := observation(status.Epoch, id)
		o.Model = "known"
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddRates([]Rate{cacheReadRate()}); err != nil {
		t.Fatal(err)
	}
	want := *Estimate(observationOf(t, s, "filled"), []Rate{cacheReadRate()})
	// The backfill record an older binary wrote: totals only.
	err := s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		h, err := s.append(st.Head, transaction{Kind: "backfill", Backfill: &backfill{RateVersion: "fixture-v1", Source: want.Source, Nanos: map[string]int64{"filled": want.Nanos}}})
		if err != nil {
			return err
		}
		_, err = s.append(h, transaction{Kind: "backfill", Backfill: &backfill{RateVersion: "replaced-v0", Source: want.Source, Nanos: map[string]int64{"stale": 5000}}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if e := estimateOf(t, s, "filled"); e == nil || e.CacheReadNanos != nil {
		t.Fatalf("fixture is not an old estimate: %+v", e)
	}
	got := summary(t, s).Coding
	if got.EstimatedUSDNanos != want.Nanos+5000 {
		t.Fatalf("an unsplit estimate left the total: %+v", got)
	}
	if got.EstimatedCacheReadUSDNanos != *want.CacheReadNanos || got.SplitRecordedUSDNanos != want.Nanos || got.SplitUnrecordedUnits != 1 {
		t.Fatalf("fill: %+v, want cache read %d of %d with one unrecorded", got, *want.CacheReadNanos, want.Nanos)
	}
}

func TestBackfillAndCacheSplitRecordsCarryTheCacheReadPart(t *testing.T) {
	s, status := splitStore(t)
	backfilled := call(status.Epoch, "haiku-call", unpackagedModel, splitAt.Add(-time.Hour))
	backfilled.Raw.CacheRead = Ptr(5000)
	recordAll(t, s, backfilled, legacyCall(status.Epoch, "old", "msg_old"))
	rates := downloadedList(t, splitAt, unpackaged...)
	if _, priced, err := s.AddPriceList(rates); err != nil || priced != 1 {
		t.Fatalf("backfill priced %d (%v)", priced, err)
	}
	sources, err := s.CacheSplitCandidates(status.Epoch, "claude-code")
	if err != nil || len(sources) != 1 {
		t.Fatalf("candidates %+v (%v)", sources, err)
	}
	splits := MatchCacheSplits(sources[0].Calls, []Observation{transcriptCall("msg_old", 300, Ptr(200))})
	if priced, err := s.ApplyCacheSplits(status.Epoch, splits); err != nil || priced != 1 {
		t.Fatalf("split priced %d (%v)", priced, err)
	}
	inUse := replaceRates(PackagedRates(), rates, true)
	check := func(s *Store) {
		t.Helper()
		for _, id := range []string{"haiku-call", "old"} {
			o := observationOf(t, s, id)
			unpriced := o
			unpriced.Estimate = nil
			want := Estimate(unpriced, inUse)
			if want == nil || want.CacheReadNanos == nil || *want.CacheReadNanos == 0 {
				t.Fatalf("%s: fixture prices no cache read: %+v", id, want)
			}
			if o.Estimate == nil || o.Estimate.CacheReadNanos == nil || *o.Estimate.CacheReadNanos != *want.CacheReadNanos {
				t.Fatalf("%s: stored %+v, want cache read %d", id, o.Estimate, *want.CacheReadNanos)
			}
		}
	}
	check(s)
	// Replay from the journal reproduces the part.
	reopened, err := Open(filepath.Dir(s.dir))
	if err != nil {
		t.Fatal(err)
	}
	reopened.now = s.now
	check(reopened)
	// A newer list replaces the rates; the recorded part stays.
	if _, _, err := s.AddPriceList(downloadedList(t, splitAt.Add(48*time.Hour), `"input": 4,`, `"input": 5,`)); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, s).Coding; got.SplitUnrecordedUnits != 0 || got.EstimatedCacheReadUSDNanos == 0 {
		t.Fatalf("recorded part lost after the list changed: %+v", got)
	}
}

// The projection built by an older binary has no columns for the part; a
// projection at another accounting version is rebuilt and gains them.
func TestOldProjectionGainsTheCacheReadColumns(t *testing.T) {
	s, status := enabledStore(t)
	if err := s.Record(observation(status.Epoch, "one")); err != nil {
		t.Fatal(err)
	}
	summary(t, s)
	db := openStoreDB(t, s)
	const oldUnits = `DROP TABLE finops_units; CREATE TABLE finops_units (id TEXT PRIMARY KEY, project TEXT, provider TEXT, model TEXT, session TEXT, source_time TEXT, item TEXT, work_type TEXT, activity TEXT, purpose TEXT, accounting TEXT, day TEXT, week TEXT, month TEXT, input INTEGER, output INTEGER, cache_read INTEGER, cache_write INTEGER, reasoning INTEGER, total INTEGER, estimated INTEGER, reported INTEGER, currency TEXT, data BLOB, units INTEGER NOT NULL, unknown_units INTEGER NOT NULL, priced_units INTEGER NOT NULL, aggregated INTEGER NOT NULL); CREATE INDEX finops_units_filter ON finops_units(project,provider,source_time,item); UPDATE finops_meta SET data=json_set(data,'$.accounting_version',7);`
	if _, err := db.Exec(oldUnits); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, s); got.Coding.Units != 1 {
		t.Fatalf("rebuilt projection lost usage: %+v", got.Coding)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('finops_units') WHERE name IN ('cache_read_estimated','split_estimated','split_units')").Scan(&n); err != nil || n != 3 {
		t.Fatalf("columns %d (%v)", n, err)
	}
}

// Usage folded into daily aggregates keeps its re-reading cost.
func TestFoldedUsageKeepsTheCacheReadCost(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 7)
	if err := s.AddRates([]Rate{cacheReadRate()}); err != nil {
		t.Fatal(err)
	}
	for d := 0; d < 12; d++ {
		o := observation(status.Epoch, "fold-"+string(rune('a'+d)))
		o.Model = "known"
		o.SourceTime = retentionNow.AddDate(0, 0, -d)
		if err := recordAt(s, o); err != nil {
			t.Fatal(err)
		}
	}
	before := summary(t, s).Coding
	if before.EstimatedCacheReadUSDNanos != 12*600 {
		t.Fatalf("before folding %+v", before)
	}
	if err := s.Maintain(retentionNow); err != nil {
		t.Fatal(err)
	}
	after := summary(t, s).Coding
	if after.EstimatedCacheReadUSDNanos != before.EstimatedCacheReadUSDNanos || after.SplitRecordedUSDNanos != before.SplitRecordedUSDNanos || after.SplitUnrecordedUnits != 0 {
		t.Fatalf("folding changed the part: before %+v after %+v", before, after)
	}
}
