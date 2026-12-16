package finops

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Claude Code reports how much of each cache write used the 5-minute and the
// 1-hour cache, which Anthropic prices at 1.25x and 2x the input price.
var splitAt = time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC)

func opusRate(t *testing.T) Rate {
	t.Helper()
	for _, r := range downloadedList(t, splitAt) {
		if r.Model == "claude-opus-5-5" {
			return r
		}
	}
	t.Fatal("fixture has no Opus 5.5 rate")
	return Rate{}
}

func splitCall(write int64, oneHour *int64) Observation {
	return Observation{Provider: "claude-code", Model: "claude-opus-5-5", SourceTime: splitAt, CacheSemantics: "separate",
		Tokens:       Tokens{Input: Ptr(2), Output: Ptr(1642), CacheRead: Ptr(38893), CacheWrite: Ptr(write)},
		CacheWrite1h: oneHour}
}

func val(p *int64) int64 {
	if p == nil {
		return -1
	}
	return *p
}

func TestAnthropicRatesCarryDerivedCacheWritePrices(t *testing.T) {
	r := opusRate(t)
	if val(r.CacheWrite5mNanosPerToken) != 5000 || val(r.CacheWrite1hNanosPerToken) != 8000 {
		t.Fatalf("Opus 5.5 at 4000 nanos input: want 5m 5000 and 1h 8000, got %d %d", val(r.CacheWrite5mNanosPerToken), val(r.CacheWrite1hNanosPerToken))
	}
	if r.CacheWriteNanosPerToken != nil {
		t.Fatal("a flat cache-write price was invented")
	}
	for _, q := range downloadedList(t, splitAt) {
		if q.Provider != "anthropic" && (q.CacheWrite5mNanosPerToken != nil || q.CacheWrite1hNanosPerToken != nil) {
			t.Fatalf("%s rate %s got Anthropic cache-write prices", q.Provider, q.Model)
		}
	}
}

func TestCacheWritePricesAreNeverRounded(t *testing.T) {
	// 1.25x of 250 nanos is not a whole number of billionths: no 5m price.
	five, hour := cacheWritePrices(250)
	if five != nil || val(hour) != 500 {
		t.Fatalf("250 nanos input: 5m %d 1h %d", val(five), val(hour))
	}
	five, hour = cacheWritePrices(100)
	if val(five) != 125 || val(hour) != 200 {
		t.Fatalf("100 nanos input: 5m %d 1h %d", val(five), val(hour))
	}
}

func TestCacheWriteSplitPricesEachDuration(t *testing.T) {
	rates := []Rate{opusRate(t)}
	base := int64(2*4000 + 1642*20000 + 38893*200)
	cases := []struct {
		name string
		o    Observation
		want int64 // -1: unpriced
	}{
		{"all one-hour", splitCall(13874, Ptr(13874)), base + 13874*8000},
		{"mixed", splitCall(300, Ptr(200)), base + 100*5000 + 200*8000},
		{"no writes", splitCall(0, nil), base},
		{"split unknown", splitCall(13874, nil), -1},
	}
	for _, c := range cases {
		got := Estimate(c.o, rates)
		switch {
		case c.want < 0 && got != nil:
			t.Errorf("%s: priced %d without knowing the cache duration", c.name, got.Nanos)
		case c.want >= 0 && (got == nil || got.Nanos != c.want):
			t.Errorf("%s: estimate %v, want %d", c.name, got, c.want)
		}
	}
	noFive := rates[0]
	noFive.CacheWrite5mNanosPerToken = nil
	if got := Estimate(splitCall(300, Ptr(200)), []Rate{noFive}); got != nil {
		t.Fatal("priced a 5-minute write with no 5-minute price")
	}
	if got := Estimate(splitCall(200, Ptr(200)), []Rate{noFive}); got == nil {
		t.Fatal("an all one-hour write needs no 5-minute price")
	}
	flat := rates[0]
	five := int64(5000)
	flat.CacheWriteNanosPerToken = &five
	if got := Estimate(splitCall(10, nil), []Rate{flat}); got == nil || got.Nanos != base+10*5000 {
		t.Fatalf("flat cache-write price: %v", got)
	}
}

func TestPriceListRoundTripsCacheWritePrices(t *testing.T) {
	rates := downloadedList(t, splitAt)
	back := compactPriceList(rates).rates()
	for i := range rates {
		a, b := rates[i], back[i]
		if val(a.CacheWrite5mNanosPerToken) != val(b.CacheWrite5mNanosPerToken) || val(a.CacheWrite1hNanosPerToken) != val(b.CacheWrite1hNanosPerToken) {
			t.Fatalf("%s lost its cache-write prices in the journal form", a.Model)
		}
	}
}

func TestBackfillPricesCallsThatCarryTheSplit(t *testing.T) {
	s, status := enabledStore(t)
	s.now = func() time.Time { return splitAt }
	useShippedRates(t, s)
	split := splitCall(13874, Ptr(13874))
	split.ID, split.CanonicalID, split.Epoch, split.Project, split.SessionID = "split", "split", status.Epoch, "project", "session"
	split.SourceID, split.Lane, split.Granularity, split.Purpose, split.Evidence = "native", "hook", "call", "coding", "metadata_only"
	split.Raw, split.Tokens = split.Tokens, Tokens{}
	legacy := split
	legacy.ID, legacy.CanonicalID, legacy.CacheWrite1h = "legacy", "legacy", nil
	for _, o := range []Observation{split, legacy} {
		if err := s.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	if stored := st.Observations["split"]; stored.Overlap != "" || stored.CacheWrite1h == nil {
		t.Fatalf("fixture recorded wrong: overlap %q, split %v", stored.Overlap, stored.CacheWrite1h)
	}
	if estimateOf(t, s, "split") != nil {
		t.Fatal("the shipped packaged rates have no cache-write price, so this starts unpriced")
	}
	if _, priced, err := s.AddPriceList(downloadedList(t, splitAt)); err != nil || priced != 1 {
		t.Fatalf("backfill priced %d (%v), want only the call with a known split", priced, err)
	}
	got := estimateOf(t, s, "split")
	if got == nil || got.RateVersion == "" {
		t.Fatalf("split call not priced: %v", got)
	}
	if estimateOf(t, s, "legacy") != nil {
		t.Fatal("call recorded without the split was priced")
	}
	replayed, err := Open(filepath.Dir(s.dir))
	if err != nil {
		t.Fatal(err)
	}
	if again := estimateOf(t, replayed, "split"); again == nil || again.Nanos != got.Nanos {
		t.Fatalf("replay changed the estimate: %v vs %v", again, got)
	}
}

func TestInconsistentSplitIsDroppedNotFatal(t *testing.T) {
	o := splitCall(100, Ptr(150))
	o.Raw, o.Tokens = o.Tokens, Tokens{}
	got, err := Normalize(o)
	if err != nil {
		t.Fatalf("record refused: %v", err)
	}
	if got.CacheWrite1h != nil || !hasIssue(got, "cache_write_split_inconsistent") {
		t.Fatalf("split kept or not reported: %v %v", got.CacheWrite1h, got.Issues)
	}
}

func hasIssue(o Observation, issue string) bool {
	for _, i := range o.Issues {
		if i == issue {
			return true
		}
	}
	return false
}

func TestSplitDoesNotChangeUsageIdentity(t *testing.T) {
	a := splitCall(100, Ptr(100))
	b := a
	b.CacheWrite1h = nil
	if !sameUsage(a, b) {
		t.Fatal("two copies of one call disagree only on the split")
	}
	// A record written before the field existed carries no key for it, so
	// old journal records encode, and hash, exactly as before.
	encoded, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "cache_write_1h") {
		t.Fatal("an unknown split is written out")
	}
}
