package finops

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

var fetchedAt = time.Date(2026, 11, 17, 8, 30, 0, 0, time.UTC)

func fixturePrices(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/llm-prices-historical.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ratesFor(rates []Rate, provider, model string) []Rate {
	var out []Rate
	for _, r := range rates {
		if r.Provider == provider && r.Model == model {
			out = append(out, r)
		}
	}
	return out
}

func deref(p *int64) int64 {
	if p == nil {
		return -1
	}
	return *p
}

func TestLLMPricesMatching(t *testing.T) {
	rates, digest, err := ParseLLMPrices(fixturePrices(t), fetchedAt)
	if err != nil {
		t.Fatal(err)
	}
	version := "llm-prices-20261117-" + digest[:12]
	for _, r := range rates {
		if r.Version != version || r.Source != LLMPricesSource || r.Currency != "USD" || !r.PublishedAt.Equal(fetchedAt) {
			t.Fatalf("snapshot identity not stamped: %+v", r)
		}
	}
	cases := []struct {
		provider, model    string
		in, out, cacheRead int64
		maxPrompt          int64
	}{
		{"anthropic", "claude-opus-5-5", 4000, 20000, 200, -1},
		{"anthropic", "claude-sonnet-5-5", 2000, 10000, 200, -1},
		{"anthropic", "claude-haiku-5-5", 100, 500, 10, 100000},
		{"openai", "gpt-6-1-sol", 2000, 10000, 100, 272000},
		{"anthropic", "claude-haiku-5-5-100k", 500, 2500, 50, -1},
		{"google", "gemini-fixture", 1000, 5000, 100, -1},
	}
	for _, c := range cases {
		got := ratesFor(rates, c.provider, c.model)
		if len(got) != 1 {
			t.Fatalf("%s/%s: %d rows, want 1", c.provider, c.model, len(got))
		}
		r := got[0]
		if r.InputNanosPerToken != c.in || r.OutputNanosPerToken != c.out || deref(r.CacheReadNanosPerToken) != c.cacheRead || deref(r.MaxPromptTokens) != c.maxPrompt || r.CacheWriteNanosPerToken != nil {
			t.Fatalf("%s/%s converted wrong: %+v", c.provider, c.model, r)
		}
		if !r.EffectiveAt.Equal(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)) || r.Until != nil {
			t.Fatalf("%s/%s: open-ended row got dates %v %v", c.provider, c.model, r.EffectiveAt, r.Until)
		}
	}
	for _, gone := range []string{"gpt-fixture-fractional"} {
		for _, r := range rates {
			if r.Model == gone {
				t.Fatalf("%s should not be a rate: %+v", gone, r)
			}
		}
	}
	dated := ratesFor(rates, "anthropic", "claude-fixture-dated")
	change := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	if len(dated) != 2 {
		t.Fatalf("dated rows: %d, want 2", len(dated))
	}
	for _, r := range dated {
		switch {
		case r.Until != nil && r.Until.Equal(change) && r.InputNanosPerToken == 5000 && r.CacheReadNanosPerToken == nil:
		case r.Until == nil && r.EffectiveAt.Equal(change) && r.InputNanosPerToken == 3000:
		default:
			t.Fatalf("dated row converted wrong: %+v", r)
		}
	}
}

func TestLLMPricesPriceRealObservations(t *testing.T) {
	rates, _, err := ParseLLMPrices(fixturePrices(t), fetchedAt)
	if err != nil {
		t.Fatal(err)
	}
	all := append(PackagedRates(), rates...)
	call := Tokens{Input: Ptr(10), Output: Ptr(2), CacheRead: Ptr(0), CacheWrite: Ptr(0)}
	for _, model := range []string{"claude-opus-5-5", "claude-sonnet-5-5"} {
		if got := Estimate(pricedObservation(t, "claude-code", model, "separate", call, callTime), all); got == nil || !strings.HasPrefix(got.RateVersion, "llm-prices-") {
			t.Fatalf("%s not priced from the download: %+v", model, got)
		}
	}
	codex := Tokens{Input: Ptr(12), Output: Ptr(2), CacheRead: Ptr(2)}
	if got := Estimate(pricedObservation(t, "codex", "gpt-6.1-sol", "subset", codex, callTime), all); got == nil || got.Nanos != 10*2000+2*10000+2*100 {
		t.Fatalf("gpt-6.1-sol: %+v", got)
	}
	writes := Tokens{Input: Ptr(10), Output: Ptr(2), CacheRead: Ptr(0), CacheWrite: Ptr(5)}
	if got := Estimate(pricedObservation(t, "claude-code", "claude-opus-5-5", "separate", writes, callTime), all); got != nil {
		t.Fatalf("a cache write was priced without a cache-write rate: %+v", got)
	}
	if got := Estimate(pricedObservation(t, "claude-code", "claude-unknown-9", "separate", call, callTime), all); got != nil {
		t.Fatalf("unknown model priced: %+v", got)
	}
}

func TestLLMPricesRejectsWholeSnapshot(t *testing.T) {
	row := func(fields string) []byte {
		return []byte(`{"prices":[{"id":"claude-opus-5-5","vendor":"anthropic","input":4,"output":20,"input_cached":0.2,"from_date":null,"to_date":null},` + fields + `]}`)
	}
	cases := map[string][]byte{
		"negative":        row(`{"id":"x","vendor":"openai","input":-1,"output":1,"input_cached":null,"from_date":null,"to_date":null}`),
		"too expensive":   row(`{"id":"x","vendor":"openai","input":10001,"output":1,"input_cached":null,"from_date":null,"to_date":null}`),
		"missing id":      row(`{"id":"","vendor":"openai","input":1,"output":1,"input_cached":null,"from_date":null,"to_date":null}`),
		"bad date":        row(`{"id":"x","vendor":"openai","input":1,"output":1,"input_cached":null,"from_date":"17/11/2026","to_date":null}`),
		"from after to":   row(`{"id":"x","vendor":"openai","input":1,"output":1,"input_cached":null,"from_date":"2026-11-10","to_date":"2026-11-10"}`),
		"not json":        []byte(`<html>`),
		"no prices":       []byte(`{"updated_at":"2026-11-12"}`),
		"no usable maker": []byte(`{"prices":[{"id":"gemini","vendor":" ","input":1,"output":1,"input_cached":null,"from_date":null,"to_date":null}]}`),
		"oversize":        append(append([]byte(`{"prices":[],"pad":"`), bytes.Repeat([]byte("x"), MaxPriceListBytes)...), []byte(`"}`)...),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, _, err := ParseLLMPrices(body, fetchedAt); !errors.Is(err, ErrInvalid) {
				t.Fatalf("accepted: %v", err)
			}
		})
	}
}

func TestLLMPricesDropsAmbiguousSpellings(t *testing.T) {
	body := []byte(`{"prices":[
		{"id":"claude-opus-5-5","vendor":"anthropic","input":4,"output":20,"input_cached":0.2,"from_date":null,"to_date":null},
		{"id":"claude-sonnet-5.5","vendor":"anthropic","input":2,"output":10,"input_cached":0.2,"from_date":null,"to_date":null},
		{"id":"claude-sonnet-5-5","vendor":"anthropic","input":3,"output":10,"input_cached":0.2,"from_date":null,"to_date":null}]}`)
	rates, _, err := ParseLLMPrices(body, fetchedAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(ratesFor(rates, "anthropic", "claude-sonnet-5-5")) != 0 || len(ratesFor(rates, "anthropic", "claude-opus-5-5")) != 1 {
		t.Fatalf("conflicting spellings kept: %+v", rates)
	}
}

func TestLLMPricesDigestFollowsEveryPricedRow(t *testing.T) {
	body := fixturePrices(t)
	_, first, err := ParseLLMPrices(body, fetchedAt)
	if err != nil {
		t.Fatal(err)
	}
	_, again, _ := ParseLLMPrices(body, fetchedAt.Add(24*time.Hour))
	gemini := bytes.Replace(body, []byte(`"input": 1, "output": 5`), []byte(`"input": 2, "output": 5`), 1)
	_, geminiChanged, _ := ParseLLMPrices(gemini, fetchedAt)
	opus := bytes.Replace(body, []byte(`"input": 4, "output": 20`), []byte(`"input": 3, "output": 20`), 1)
	_, opusChanged, _ := ParseLLMPrices(opus, fetchedAt)
	if first != again {
		t.Fatal("digest moved without a change to the list")
	}
	if first == geminiChanged {
		t.Fatal("digest ignored a Google price change")
	}
	if first == opusChanged {
		t.Fatal("digest ignored an Anthropic price change")
	}
}

func TestLLMPricesSeveralTiersEndWhereTheNextBegins(t *testing.T) {
	body := []byte(`{"prices":[
		{"id":"gpt-tiered","vendor":"openai","input":1,"output":2,"input_cached":null,"from_date":null,"to_date":null},
		{"id":"gpt-tiered-272k","vendor":"openai","input":2,"output":4,"input_cached":null,"from_date":null,"to_date":null},
		{"id":"gpt-tiered-128k","vendor":"openai","input":3,"output":6,"input_cached":null,"from_date":null,"to_date":null}]}`)
	first := ""
	for range 20 {
		rates, digest, err := ParseLLMPrices(body, fetchedAt)
		if err != nil {
			t.Fatal(err)
		}
		if len(rates) != 3 || deref(rates[0].MaxPromptTokens) != 128000 || deref(rates[1].MaxPromptTokens) != 272000 || rates[2].MaxPromptTokens != nil {
			t.Fatalf("tiered model: %+v", rates)
		}
		if first == "" {
			first = digest
		} else if digest != first {
			t.Fatal("the same list parsed to two versions")
		}
	}
}

func TestLLMPricesRepeatedRows(t *testing.T) {
	row := `{"id":"claude-opus-5-5","vendor":"anthropic","input":4,"output":20,"input_cached":0.2,"from_date":null,"to_date":null}`
	other := `{"id":"claude-sonnet-5.5","vendor":"anthropic","input":2,"output":10,"input_cached":0.2,"from_date":null,"to_date":null}`
	rates, _, err := ParseLLMPrices([]byte(`{"prices":[`+row+`,`+row+`,`+other+`]}`), fetchedAt)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(ratesFor(rates, "anthropic", "claude-opus-5-5")); n != 1 {
		t.Fatalf("an identical repeated row kept %d times", n)
	}
	if err := validPriceList(rates); err != nil {
		t.Fatalf("the parsed list would be refused by the store: %v", err)
	}
	conflicting := strings.Replace(row, `"input":4`, `"input":5`, 1)
	rates, _, err = ParseLLMPrices([]byte(`{"prices":[`+row+`,`+conflicting+`,`+other+`]}`), fetchedAt)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(ratesFor(rates, "anthropic", "claude-opus-5-5")); n != 0 {
		t.Fatalf("a model with two prices for one date kept %d rows", n)
	}
}
