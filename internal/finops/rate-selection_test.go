package finops

import (
	"testing"
	"time"
)

func snapshotRate(model string, input int64, from time.Time, until *time.Time, published time.Time) Rate {
	r := Rate{Version: "llm-prices-test", Provider: "claude-code", Model: model, EffectiveAt: from, Until: until,
		Source: "https://www.llm-prices.com/historical-v1.json", Currency: "USD", InputNanosPerToken: input,
		OutputNanosPerToken: input * 5, PublishedAt: published}
	cached := input / 10
	r.CacheReadNanosPerToken = &cached
	return r
}

var (
	floor     = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	published = time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC)
	callTime  = time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	plainCall = Tokens{Input: Ptr(10), Output: Ptr(2), CacheRead: Ptr(0), CacheWrite: Ptr(0)}
)

func TestSnapshotBeatsPackagedDespiteEarlierEffectiveDate(t *testing.T) {
	rates := append(PackagedRates(), snapshotRate("claude-opus-5-5", 3000, floor, nil, published))
	got := Estimate(pricedObservation(t, "claude-code", "claude-opus-5-5", "separate", plainCall, callTime), rates)
	if got == nil || got.RateVersion != "llm-prices-test" || got.Nanos != 10*3000+2*15000 {
		t.Fatalf("snapshot not preferred: %+v", got)
	}
}

func TestNewerSnapshotWinsAndTiesAreDeterministic(t *testing.T) {
	older := snapshotRate("claude-opus-5-5", 3000, floor, nil, published.Add(-24*time.Hour))
	older.Version = "llm-prices-a"
	newer := snapshotRate("claude-opus-5-5", 1000, floor, nil, published)
	newer.Version = "llm-prices-b"
	o := pricedObservation(t, "claude-code", "claude-opus-5-5", "separate", plainCall, callTime)
	for _, rates := range [][]Rate{{older, newer}, {newer, older}} {
		if got := Estimate(o, rates); got == nil || got.RateVersion != "llm-prices-b" {
			t.Fatalf("newer snapshot not chosen: %+v", got)
		}
	}
	twin := newer
	twin.Version = "llm-prices-c"
	twin.InputNanosPerToken = 7
	for _, rates := range [][]Rate{{newer, twin}, {twin, newer}} {
		if got := Estimate(o, rates); got == nil || got.RateVersion != "llm-prices-c" {
			t.Fatalf("tie not broken by version: %+v", got)
		}
	}
}

func TestDatedRowsForOneModelSurvive(t *testing.T) {
	change := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	before := snapshotRate("claude-opus-5-5", 5000, floor, &change, time.Time{})
	after := snapshotRate("claude-opus-5-5", 4000, change, nil, time.Time{})
	s, _ := enabledStore(t)
	if err := s.AddRates([]Rate{before, after}); err != nil {
		t.Fatal(err)
	}
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	kept := 0
	for _, r := range st.Head.Control.Rates {
		if r.Version == "llm-prices-test" {
			kept++
		}
	}
	if kept != 2 {
		t.Fatalf("dated rows for one model collapsed: kept %d of 2", kept)
	}
	if err := s.AddRates([]Rate{after}); err == nil {
		t.Fatal("an identical dated row was accepted twice")
	}
	early := pricedObservation(t, "claude-code", "claude-opus-5-5", "separate", plainCall, change.Add(-time.Hour))
	late := pricedObservation(t, "claude-code", "claude-opus-5-5", "separate", plainCall, change.Add(time.Hour))
	if got := Estimate(early, []Rate{before, after}); got == nil || got.Nanos != 10*5000+2*25000 {
		t.Fatalf("before the change: %+v", got)
	}
	if got := Estimate(late, []Rate{before, after}); got == nil || got.Nanos != 10*4000+2*20000 {
		t.Fatalf("after the change: %+v", got)
	}
}

func TestModelIdsMatchAcrossSpellings(t *testing.T) {
	cases := []struct{ rate, observed string }{
		{"claude-sonnet-5.5", "claude-sonnet-5-5"},
		{"claude-opus-5-5", "claude-opus-5-5-20261101"},
		{"gpt-6.1-sol", "GPT-6.1-Sol"},
	}
	for _, c := range cases {
		r := snapshotRate(c.rate, 1000, floor, nil, published)
		if got := Estimate(pricedObservation(t, "claude-code", c.observed, "separate", plainCall, callTime), []Rate{r}); got == nil {
			t.Fatalf("%q did not match %q", c.observed, c.rate)
		}
	}
	for _, near := range []string{"claude-opus-5", "claude-opus-5-5-1m", "claude-opus-5-5-2026"} {
		r := snapshotRate("claude-opus-5-5", 1000, floor, nil, published)
		if got := Estimate(pricedObservation(t, "claude-code", near, "separate", plainCall, callTime), []Rate{r}); got != nil {
			t.Fatalf("%q matched claude-opus-5-5 by guesswork", near)
		}
	}
}

func TestTierCapCountsTheWholePrompt(t *testing.T) {
	capped := func(provider string) Rate {
		r := snapshotRate("gpt-6-sol", 1000, floor, nil, published)
		r.Provider, r.MaxPromptTokens = provider, Ptr(272000)
		return r
	}
	cases := []struct {
		name, provider, semantics string
		raw                       Tokens
		priced                    bool
	}{
		{"subset at cap", "codex", "subset", Tokens{Input: Ptr(272000), Output: Ptr(1), CacheRead: Ptr(80000)}, true},
		{"subset over cap with cached input", "codex", "subset", Tokens{Input: Ptr(272001), Output: Ptr(1), CacheRead: Ptr(80000)}, false},
		{"separate at cap", "claude-code", "separate", Tokens{Input: Ptr(200000), Output: Ptr(1), CacheRead: Ptr(72000), CacheWrite: Ptr(0)}, true},
		{"separate over cap", "claude-code", "separate", Tokens{Input: Ptr(200000), Output: Ptr(1), CacheRead: Ptr(72001), CacheWrite: Ptr(0)}, false},
		{"default at cap", "claude-code", "", Tokens{Input: Ptr(272000), Output: Ptr(1)}, true},
		{"default over cap", "claude-code", "", Tokens{Input: Ptr(272001), Output: Ptr(1)}, false},
		{"unknown input", "claude-code", "", Tokens{Output: Ptr(1)}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Estimate(pricedObservation(t, c.provider, "gpt-6-sol", c.semantics, c.raw, callTime), []Rate{capped(c.provider)})
			if (got != nil) != c.priced {
				t.Fatalf("priced=%v, want %v (%+v)", got != nil, c.priced, got)
			}
		})
	}
}
