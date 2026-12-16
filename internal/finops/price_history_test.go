package finops

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

// A price change splits costs by date: llm-prices is refreshed daily, and a
// call is priced at the price in effect when it was made, even when it is
// priced after a later list arrived.
var (
	dayOne      = time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC) // list A fetched
	dayTwo      = time.Date(2026, 11, 18, 8, 0, 0, 0, time.UTC) // list B fetched
	opusRow     = `{"id": "claude-opus-5-5", "vendor": "anthropic", "name": "Claude Opus 5.5", "input": 4, "output": 20, "input_cached": 0.2, "from_date": null, "to_date": null}`
	opusDoubled = `{"id": "claude-opus-5-5", "vendor": "anthropic", "name": "Claude Opus 5.5", "input": 8, "output": 20, "input_cached": 0.2, "from_date": null, "to_date": null}`
)

// opusNanos is what call() costs at an Opus input price in nanos per token.
func opusNanos(input int64) int64 { return 10*input + 2*20000 }

func downloadedRows(t *testing.T, s *Store, model string) []Rate {
	t.Helper()
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	var out []Rate
	for _, r := range st.Head.Control.Rates {
		if !r.PublishedAt.IsZero() && canonicalModel(r.Model) == model {
			out = append(out, r)
		}
	}
	return out
}

func TestPriceChangeSplitsCostsByDate(t *testing.T) {
	s, status := enabledStore(t)
	listA, listB := downloadedList(t, dayOne), downloadedList(t, dayTwo, opusRow, opusDoubled)
	s.now = func() time.Time { return dayOne }
	if _, _, err := s.AddPriceList(listA); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return dayOne.Add(5 * time.Hour) }
	if err := s.Record(call(status.Epoch, "day-one-on-time", "claude-opus-5-5", dayOne.Add(4*time.Hour))); err != nil {
		t.Fatal(err)
	}
	onTime := estimateOf(t, s, "day-one-on-time")
	if onTime == nil || onTime.Nanos != opusNanos(4000) || onTime.RateVersion != listA[0].Version {
		t.Fatalf("fixture premise: a day-one call priced on day one costs list A's price: %+v", onTime)
	}
	kept, _ := json.Marshal(onTime)

	s.now = func() time.Time { return dayTwo.Add(time.Hour) }
	if stored, _, err := s.AddPriceList(listB); err != nil || !stored {
		t.Fatalf("list B: stored=%v err=%v", stored, err)
	}
	assertProjectionMatchesRebuild(t, s)
	// A day-one call that reaches the ledger only now, and a day-two call.
	for _, o := range []Observation{call(status.Epoch, "day-one-late", "claude-opus-5-5", dayOne.Add(5*time.Hour)), call(status.Epoch, "day-two", "claude-opus-5-5", dayTwo.Add(30*time.Minute))} {
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	if late := estimateOf(t, s, "day-one-late"); late == nil || late.Nanos != opusNanos(4000) || late.RateVersion != listA[0].Version {
		t.Fatalf("a day-one call priced after list B: %+v, want list A's %d", late, opusNanos(4000))
	}
	if two := estimateOf(t, s, "day-two"); two == nil || two.Nanos != opusNanos(8000) || two.RateVersion != listB[0].Version {
		t.Fatalf("a day-two call: %+v, want list B's %d", two, opusNanos(8000))
	}
	if again, _ := json.Marshal(estimateOf(t, s, "day-one-on-time")); string(again) != string(kept) {
		t.Fatalf("an existing estimate changed:\nbefore %s\nafter  %s", kept, again)
	}
	// Replay builds the same history.
	replayed, err := Open(filepath.Dir(s.dir))
	if err != nil {
		t.Fatal(err)
	}
	replayed.now = s.now
	if err := replayed.Record(call(status.Epoch, "day-one-after-replay", "claude-opus-5-5", dayOne.Add(6*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if e := estimateOf(t, replayed, "day-one-after-replay"); e == nil || e.Nanos != opusNanos(4000) {
		t.Fatalf("after replay a day-one call costs %+v", e)
	}
}

func TestUnchangedModelGainsNoRow(t *testing.T) {
	s, _ := enabledStore(t)
	if _, _, err := s.AddPriceList(downloadedList(t, dayOne)); err != nil {
		t.Fatal(err)
	}
	listB := downloadedList(t, dayTwo, opusRow, opusDoubled)
	if _, _, err := s.AddPriceList(listB); err != nil {
		t.Fatal(err)
	}
	sonnet := downloadedRows(t, s, "claude-sonnet-5-5")
	if len(sonnet) != 1 || sonnet[0].Version != listB[0].Version || !sonnet[0].EffectiveAt.Equal(priceListFloor) || sonnet[0].Until != nil {
		t.Fatalf("Sonnet, whose price did not change: %+v", sonnet)
	}
	opus := downloadedRows(t, s, "claude-opus-5-5")
	if len(opus) != 2 || !opus[0].EffectiveAt.Equal(priceListFloor) || opus[0].Until == nil || !opus[0].Until.Equal(dayTwo) || !opus[1].EffectiveAt.Equal(dayTwo) || opus[1].Until != nil {
		t.Fatalf("Opus, whose price changed: %+v", opus)
	}
	inUse, err := s.PriceListInUse()
	if err != nil || inUse.Version != listB[0].Version || inUse.Rows != len(listB) {
		t.Fatalf("list in use %+v (%v), want B with %d rows", inUse, err, len(listB))
	}
}

// When llm-prices dates a change itself, its date wins over the fetch time.
func TestLLMPricesDatesWinOverFetchTimes(t *testing.T) {
	s, status := enabledStore(t)
	if _, _, err := s.AddPriceList(downloadedList(t, dayOne)); err != nil {
		t.Fatal(err)
	}
	dated := `{"id": "claude-opus-5-5", "vendor": "anthropic", "name": "Claude Opus 5.5", "input": 4, "output": 20, "input_cached": 0.2, "from_date": null, "to_date": "2026-11-15"},
    {"id": "claude-opus-5-5", "vendor": "anthropic", "name": "Claude Opus 5.5", "input": 8, "output": 20, "input_cached": 0.2, "from_date": "2026-11-15", "to_date": null}`
	s.now = func() time.Time { return dayTwo.Add(time.Hour) }
	if _, _, err := s.AddPriceList(downloadedList(t, dayTwo, opusRow, dated)); err != nil {
		t.Fatal(err)
	}
	for id, at := range map[string]time.Time{"before-change": time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC), "after-change": time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)} {
		if err := s.Record(call(status.Epoch, id, "claude-opus-5-5", at)); err != nil {
			t.Fatal(err)
		}
	}
	if e := estimateOf(t, s, "before-change"); e == nil || e.Nanos != opusNanos(4000) {
		t.Fatalf("before llm-prices' from_date: %+v", e)
	}
	// Before list B's fetch time, but after the date llm-prices gives.
	if e := estimateOf(t, s, "after-change"); e == nil || e.Nanos != opusNanos(8000) {
		t.Fatalf("after llm-prices' from_date: %+v", e)
	}
}

func TestClosedPricesArePrunedAfterRetention(t *testing.T) {
	s, status := retentionStore(t, t.TempDir(), 1)
	if _, _, err := s.AddPriceList(downloadedList(t, dayOne)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AddPriceList(downloadedList(t, dayTwo, opusRow, opusDoubled)); err != nil {
		t.Fatal(err)
	}
	later := dayTwo.AddDate(0, 0, 3)
	if err := recordAt(s, call(status.Epoch, "recent", "claude-opus-5-5", later)); err != nil {
		t.Fatal(err)
	}
	priced, _ := json.Marshal(estimateOf(t, s, "recent"))
	if got := downloadedRows(t, s, "claude-opus-5-5"); len(got) != 2 {
		t.Fatalf("fixture premise: Opus has a closed and an open row: %+v", got)
	}
	if err := s.Maintain(later); err != nil {
		t.Fatal(err)
	}
	opus := downloadedRows(t, s, "claude-opus-5-5")
	if len(opus) != 1 || opus[0].Until != nil || opus[0].InputNanosPerToken != 8000 {
		t.Fatalf("after retention: %+v, want only the open price", opus)
	}
	if again, _ := json.Marshal(estimateOf(t, s, "recent")); string(again) != string(priced) {
		t.Fatalf("pruning changed an estimate:\nbefore %s\nafter  %s", priced, again)
	}
	for _, r := range PackagedRates() {
		if r.Until != nil && r.Until.Before(later) {
			st, _ := s.loadState(0)
			if !packagedCurrent(st.Head.Control.Rates) {
				t.Fatal("pruning removed packaged rows, which would swap them back every pass")
			}
			break
		}
	}
}
