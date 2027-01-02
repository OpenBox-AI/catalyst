package finops

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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

// The price for a larger prompt is the list's own, for the whole call.
func TestALargerPromptTakesItsOwnPrice(t *testing.T) {
	packaged := PackagedRates()
	claude := func(cached int64) Tokens {
		return Tokens{Input: Ptr(1000), Output: Ptr(1000), CacheRead: Ptr(cached), CacheWrite: Ptr(0)}
	}
	subset := func(in, cached int64) Tokens {
		return Tokens{Input: Ptr(in), Output: Ptr(1000), CacheRead: Ptr(cached)}
	}
	for _, tc := range []struct {
		name, provider, model, semantics string
		raw                              Tokens
		want                             int64
	}{
		{"haiku at the limit", "claude-code", "claude-haiku-5-5", "separate", claude(99000), 1000*100 + 1000*500 + 99000*10},
		{"haiku above it", "claude-code", "claude-haiku-5-5", "separate", claude(99001), 1000*500 + 1000*2500 + 99001*50},
		{"codex at the limit", "codex", "gpt-6.2-sol", "subset", subset(272000, 250000), 79_000_000},
		{"codex above it", "codex", "gpt-6.2-sol", "subset", subset(272001, 250000), 22001*4000 + 1000*15000 + 250000*200},
		{"muse at the limit", "muse", "muse-ember-1.0", "subset", subset(200000, 150000), 50000*100 + 1000*500 + 150000*4},
		{"muse above it", "muse", "muse-ember-1.0", "subset", subset(200001, 150000), 50001*300 + 1000*1500 + 150000*12},
	} {
		got := Estimate(pricedObservation(t, tc.provider, tc.model, tc.semantics, tc.raw, callTime), packaged)
		if got == nil || got.Nanos != tc.want {
			t.Errorf("%s: %+v, want %d", tc.name, got, tc.want)
		}
	}
	// Both cache-write prices follow the larger size.
	o := pricedObservation(t, "claude-code", "claude-haiku-5-5", "separate", Tokens{Input: Ptr(1000), Output: Ptr(0), CacheRead: Ptr(0), CacheWrite: Ptr(100000)}, callTime)
	o.CacheWrite1h = Ptr(40000)
	if got := Estimate(o, packaged); got == nil || got.Nanos != 1000*500+60000*625+40000*1000 {
		t.Errorf("cache writes: %+v", got)
	}
	// A window over several requests, or one recorded before that was known,
	// says nothing about the size of each.
	window := func(input int64, evidence string) *Money {
		o := pricedObservation(t, "codex", "gpt-6.2-sol", "subset", subset(input, 0), callTime)
		o.Granularity, o.Evidence = "window", evidence
		return Estimate(o, packaged)
	}
	if got := window(300000, "metadata_only"); got != nil {
		t.Errorf("several requests were priced as one large prompt: %+v", got)
	}
	if window(200000, "metadata_only") == nil || window(300000, EvidenceSingleRequest) == nil {
		t.Error("a window lost its price")
	}
}

func TestPromptSizesPickOneRange(t *testing.T) {
	row := func(id, input, from, to string) string {
		date := func(s string) string {
			if s == "" {
				return "null"
			}
			return `"` + s + `"`
		}
		return `{"id":"` + id + `","vendor":"openai","input":` + input + `,"output":0,"input_cached":null,"from_date":` + date(from) + `,"to_date":` + date(to) + `}`
	}
	parse := func(at time.Time, rows ...string) []Rate {
		rates, _, err := ParseLLMPrices([]byte(`{"prices":[`+strings.Join(rows, ",")+`]}`), at)
		if err != nil {
			t.Fatal(err)
		}
		return rates
	}
	cost := func(rates []Rate, prompt int64, at time.Time) int64 {
		if e := Estimate(pricedObservation(t, "codex", "gpt-x", "", Tokens{Input: Ptr(prompt), Output: Ptr(0)}, at), rates); e != nil {
			return e.Nanos / prompt
		}
		return -1
	}
	// The middle size has a price finer than a billionth, so it can't be used.
	rates := parse(fetchedAt, row("gpt-x", "1", "", ""), row("gpt-x-400k", "4", "", ""), row("gpt-x-200k", "2.00001", "", ""), row("gpt-x-100k", "3", "", ""))
	for prompt, want := range map[int64]int64{100000: 1000, 100001: 3000, 200000: 3000, 200001: -1, 400000: -1, 400001: 4000} {
		if got := cost(rates, prompt, callTime); got != want {
			t.Errorf("%d tokens cost %d each, want %d", prompt, got, want)
		}
	}
	// Dated prices of a size apply on their own dates.
	rates = parse(fetchedAt, row("gpt-x", "1", "", ""), row("gpt-x-100k", "5", "", "2026-11-10"), row("gpt-x-100k", "3", "2026-11-10", ""))
	change := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	if a, b := cost(rates, 150000, change.Add(-time.Hour)), cost(rates, 150000, change); a != 5000 || b != 3000 {
		t.Errorf("dated size prices: %d, %d", a, b)
	}
	// A download without the size doesn't borrow the packaged price for it, and
	// a later download with a changed size price starts there.
	first := parse(fetchedAt, row("gpt-x", "1", "", ""), row("gpt-x-100k", "3", "", ""))
	later := fetchedAt.Add(48 * time.Hour)
	merged := mergeDownloaded(first, parse(later, row("gpt-x", "1", "", ""), row("gpt-x-100k", "6", "", "")))
	if a, b := cost(merged, 150000, fetchedAt), cost(merged, 150000, later.Add(time.Hour)); a != 3000 || b != 6000 {
		t.Errorf("size price history: %d, %d", a, b)
	}
	// A later list that moves the size doesn't price what was sent before it.
	for _, sizes := range [][2]string{{"100k", "200k"}, {"200k", "100k"}} {
		merged = mergeDownloaded(parse(fetchedAt, row("gpt-x", "1", "", ""), row("gpt-x-"+sizes[0], "3", "", "")), parse(later, row("gpt-x", "1", "", ""), row("gpt-x-"+sizes[1], "6", "", "")))
		if a, b := cost(merged, 250000, fetchedAt), cost(merged, 250000, later.Add(time.Hour)); a != 3000 || b != 6000 {
			t.Errorf("size moved from %s to %s: %d, %d", sizes[0], sizes[1], a, b)
		}
	}
	packaged := parse(fetchedAt, row("gpt-x", "1", "", ""), row("gpt-x-100k", "3", "", ""))
	for i := range packaged {
		packaged[i].PublishedAt = time.Time{}
	}
	bare := slices.DeleteFunc(slices.Clone(first), func(r Rate) bool { return r.Model == "gpt-x-100k" })
	if got := cost(append(packaged, bare...), 150000, callTime); got != -1 {
		t.Errorf("a packaged size price filled in for a download: %d", got)
	}
}

// Every Claude model in the packaged list is priced under its API id, so an
// odd spelling in the list is caught here.
func TestPackagedClaudeModelsMatchTheirAPIIDs(t *testing.T) {
	ids := map[string]string{
		"claude-3-haiku": "claude-3-haiku-20240307", "claude-3-opus": "claude-3-opus-20240229",
		"claude-3-5-haiku": "claude-3-5-haiku-20241022", "claude-3-5-sonnet": "claude-3-5-sonnet-20241022", "claude-3-7-sonnet": "claude-3-7-sonnet-20250219",
		"claude-haiku-4-5": "claude-haiku-4-5-20251001",
	}
	current := regexp.MustCompile(`^claude-(opus|sonnet|haiku|fable|mythos)-\d+(-\d{1,2})?$`)
	rates := PackagedRates()
	seen := map[string]bool{}
	for _, r := range rates {
		if _, _, tier := promptTier(r.Model); r.Provider != anthropicMaker || tier {
			continue
		}
		id := ids[r.Model]
		if id == "" {
			if id = r.Model; !current.MatchString(id) {
				t.Errorf("%s does not look like an API id: add the real one here, and an alias if it differs", r.Model)
			}
		}
		seen[id] = true
		if Estimate(pricedObservation(t, "claude-code", id, "separate", plainCall, callTime), rates) == nil {
			t.Errorf("%s has no price", id)
		}
	}
	for _, id := range ids {
		if !seen[id] {
			t.Errorf("%s is not in the packaged list", id)
		}
	}
	for _, id := range []string{"claude-haiku-4-5", "claude-haiku-4-5-20251001"} {
		call := Tokens{Input: Ptr(1000), Output: Ptr(1000), CacheRead: Ptr(0), CacheWrite: Ptr(0)}
		if got := Estimate(pricedObservation(t, "claude-code", id, "separate", call, callTime), rates); got == nil || got.Nanos != 6_000_000 {
			t.Errorf("%s: %+v", id, got)
		}
	}
}

func TestHaiku45UnderBothSpellings(t *testing.T) {
	row := func(id, input string) string {
		return `{"id":"` + id + `","vendor":"anthropic","input":` + input + `,"output":5,"input_cached":0.1,"from_date":null,"to_date":null}`
	}
	other := row("claude-opus-5-5", "4")
	for _, tc := range []struct {
		price string
		rows  int
	}{{"1", 1}, {"2", 0}} {
		rates, _, err := ParseLLMPrices([]byte(`{"prices":[`+row("claude-4.5-haiku", "1")+`,`+row("claude-haiku-4.5", tc.price)+`,`+other+`]}`), fetchedAt)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(ratesFor(rates, "anthropic", "claude-haiku-4-5")); n != tc.rows {
			t.Errorf("second spelling at %s: %d rows, want %d", tc.price, n, tc.rows)
		}
	}
}

// A newer list fills in the calls it can now price, once, and leaves the
// amounts already stored.
func TestBackfillPricesLongPromptsAndHaiku45(t *testing.T) {
	s, status := enabledStore(t)
	s.now = func() time.Time { return splitAt }
	useShippedRates(t, s)
	prompt := func(id, model string, input int64) Observation {
		o := call(status.Epoch, id, model, splitAt.Add(-time.Hour))
		o.Raw.Input = Ptr(input)
		return o
	}
	recordAll(t, s, prompt("long", "claude-haiku-5-5", 150_000), prompt("haiku", "claude-haiku-4-5", 1000), prompt("plain", "claude-sonnet-5-5", 1000))
	plain := estimateOf(t, s, "plain")
	if plain == nil || estimateOf(t, s, "long") != nil || estimateOf(t, s, "haiku") != nil {
		t.Fatalf("fixture: plain %v, long %v, haiku %v", plain, estimateOf(t, s, "long"), estimateOf(t, s, "haiku"))
	}
	list := []byte(`{"updated_at":"2026-12-01","prices":[
{"id":"claude-4.5-haiku","vendor":"anthropic","name":"Claude Haiku 4.5","input":1,"output":5,"input_cached":0.1},
{"id":"claude-haiku-5-5","vendor":"anthropic","name":"Claude Haiku 5.5","input":0.1,"output":0.5,"input_cached":0.01},
{"id":"claude-haiku-5-5-100k","vendor":"anthropic","name":"Claude Haiku 5.5 (>100k)","input":0.5,"output":2.5,"input_cached":0.05}]}`)
	rates, _, err := ParseLLMPrices(list, splitAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, n, err := s.AddPriceList(rates); err != nil || n != 2 {
		t.Fatalf("priced %d (%v), want 2", n, err)
	}
	if got := estimateOf(t, s, "long"); got == nil || got.Nanos != 150_000*500+2*2500 {
		t.Errorf("long prompt %+v", got)
	}
	if got := estimateOf(t, s, "haiku"); got == nil || got.Nanos != 1000*1000+2*5000 {
		t.Errorf("Haiku 4.5 %+v", got)
	}
	if got := estimateOf(t, s, "plain"); got.Nanos != plain.Nanos || got.RateVersion != plain.RateVersion {
		t.Errorf("a stored amount changed: %+v", got)
	}
	if _, n, err := s.AddPriceList(rates); err != nil || n != 0 {
		t.Errorf("priced %d again (%v)", n, err)
	}
}
