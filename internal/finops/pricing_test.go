package finops

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFixedMoneyCacheSemanticsAndImmutableVersions(t *testing.T) {
	s, status := enabledStore(t)
	rate := Rate{Version: "fixture-v1", Provider: "claude-code", Model: "known", EffectiveAt: time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC), Source: "https://example.test/verified-pricing", Currency: "USD", InputNanosPerToken: 4000, OutputNanosPerToken: 20000, CacheReadNanosPerToken: Ptr(200), CacheWriteNanosPerToken: Ptr(5000)}
	if err := s.AddRates([]Rate{rate}); err != nil {
		t.Fatal(err)
	}
	o := observation(status.Epoch, "priced")
	o.Model = "known"
	o.Reported = &Money{Currency: "EUR", Nanos: 123, Source: "provider_reported"}
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	before := summary(t, s)
	want := int64(10*4000 + 4*20000 + 3*200 + 2*5000)
	if before.Coding.EstimatedUSDNanos != want || before.Coding.Reported["EUR"] != 123 {
		t.Fatalf("wrong money %+v", before.Coding)
	}
	rate.Version = "fixture-v2"
	rate.InputNanosPerToken = 8000
	if err := s.AddRates([]Rate{rate}); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, s); got.Coding.EstimatedUSDNanos != want {
		t.Fatal("historical estimate changed")
	}
	if err := s.AddRates([]Rate{rate}); err == nil {
		t.Fatal("mutable version accepted")
	}
}
func TestUnknownModelMissingRateAndCacheWriteRemainUnpriced(t *testing.T) {
	o, _ := Normalize(observation(1, "a"))
	rate := Rate{Version: "fixture", Provider: o.Provider, Model: "known", Source: "https://example.test", Currency: "USD", InputNanosPerToken: 10, OutputNanosPerToken: 20, CacheReadNanosPerToken: Ptr(1)}
	o.Model = "known"
	if got := Estimate(o, []Rate{rate}); got != nil {
		t.Fatal("unknown cache write TTL priced")
	}
	o.Tokens.CacheWrite = Ptr(0)
	if got := Estimate(o, []Rate{rate}); got == nil {
		t.Fatal("zero cache write requires no TTL rate")
	}
	o.Model = "mixed"
	if got := Estimate(o, []Rate{rate}); got != nil {
		t.Fatal("mixed model priced")
	}
}
func TestOverlapAndGenerationConflictsAreNotAdded(t *testing.T) {
	s, status := enabledStore(t)
	o := observation(status.Epoch, "call")
	o.TurnID = "turn"
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	rollup := observation(status.Epoch, "rollup")
	rollup.Granularity = "turn"
	rollup.TurnID = "turn"
	if err := s.Record(rollup); err != nil {
		t.Fatal(err)
	}
	session := observation(status.Epoch, "sessiontotal")
	session.Granularity = "session"
	if err := s.Record(session); err != nil {
		t.Fatal(err)
	}
	got := summary(t, s)
	if got.Coding.Units != 1 || got.Uncertain.Units != 1 || got.SessionAggregates.Units != 1 {
		t.Fatalf("overlap inflated: %+v", got)
	}
	update := o
	update.ID = "replacement"
	update.Raw.Input = Ptr(20)
	update.Generation = &SourceGeneration{Generation: "replacement"}
	if err := s.Record(update); err != nil {
		t.Fatal(err)
	}
	got = summary(t, s)
	if got.Coding.Units != 0 || got.Uncertain.Units != 2 {
		t.Fatal("generation conflict incorrectly added")
	}
}
func TestStatusCreatesNoLedger(t *testing.T) {
	home := t.TempDir()
	s, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	status, err := s.Status()
	if err != nil || !status.Settings.Enabled || !status.Settings.Suggestions || Exists(home) {
		t.Fatalf("status of an absent ledger changed storage or reported it off: %+v %v", status, err)
	}
}

func pricedObservation(t *testing.T, provider, model, semantics string, raw Tokens, at time.Time) Observation {
	t.Helper()
	o := observation(1, "o")
	o.Provider, o.Model, o.CacheSemantics, o.Raw, o.SourceTime = provider, model, semantics, raw, at
	n, err := Normalize(o)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// The models the hand-written packaged table priced (2026-11-16) keep their
// prices under the llm-prices snapshot that replaced it, with one deliberate
// difference: llm-prices charges Sonnet 5.5 cache reads $0.20/M where the
// table had $0.10/M. A dated id such as claude-opus-5-5-20261101 still finds
// its row (rate-selection_test.go).
func TestSnapshotPricesTheShippedModelsAsBefore(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "packaged-rates-2026-11-16.json"))
	if err != nil {
		t.Fatal(err)
	}
	var shipped []Rate
	if err = json.Unmarshal(b, &shipped); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	for _, r := range shipped {
		cacheRead := *r.CacheReadNanosPerToken
		if r.Model == "claude-sonnet-5-5" {
			cacheRead = 200
		}
		semantics := "separate"
		raw := Tokens{Input: Ptr(100), Output: Ptr(10), CacheRead: Ptr(50), CacheWrite: Ptr(0)}
		if r.Provider == "codex" {
			semantics = "subset"
			raw = Tokens{Input: Ptr(150), Output: Ptr(10), CacheRead: Ptr(50)}
		}
		want := 100*r.InputNanosPerToken + 10*r.OutputNanosPerToken + 50*cacheRead
		got := Estimate(pricedObservation(t, r.Provider, r.Model, semantics, raw, at), PackagedRates())
		if got == nil || got.Nanos != want || got.Source != LLMPricesSource {
			t.Fatalf("%s/%s: got %+v, want %d nanos from llm-prices", r.Provider, r.Model, got, want)
		}
	}
}
