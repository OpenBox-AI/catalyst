package finops

import (
	"testing"
	"time"
)

// Prices belong to a model's maker, not to the tool that called the model, so
// any tool calling a listed model is priced: Claude Code, Codex, Muse, and a
// tool OpenBox does not integrate with yet.
var toolsAt = time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC)

func toolCall(tool, model string) Observation {
	return Observation{Provider: tool, Model: model, SourceTime: toolsAt, CacheSemantics: "separate",
		Tokens: Tokens{Input: Ptr(100), Output: Ptr(10), CacheRead: Ptr(0), CacheWrite: Ptr(0)}}
}

func TestEstimatePricesAnyToolByModel(t *testing.T) {
	rates := downloadedList(t, toolsAt)
	want := Estimate(toolCall("claude-code", "claude-opus-5-5"), rates)
	if want == nil {
		t.Fatal("Claude Code call of a listed model is unpriced")
	}
	for _, tool := range []string{"muse", "some-future-tool"} {
		got := Estimate(toolCall(tool, "claude-opus-5-5"), rates)
		if got == nil || got.Nanos != want.Nanos || got.RateVersion != want.RateVersion {
			t.Errorf("%s calling claude-opus-5-5: %v, want %v", tool, got, want)
		}
	}
}

func TestParseLLMPricesKeepsEveryMaker(t *testing.T) {
	makers := map[string]bool{}
	for _, r := range downloadedList(t, toolsAt) {
		makers[r.Provider] = true
	}
	for _, m := range []string{"anthropic", "openai", "google"} {
		if !makers[m] {
			t.Errorf("no %s rates kept", m)
		}
	}
	if makers["claude-code"] || makers["codex"] {
		t.Error("downloaded rates are still keyed by tool")
	}
}

func TestToolKeyedPackagedRatesStillPriceEveryTool(t *testing.T) {
	packaged := PackagedRates()
	for _, tool := range []string{"claude-code", "muse"} {
		o := toolCall(tool, "claude-opus-5-5")
		if got := Estimate(o, packaged); got == nil {
			t.Errorf("%s: packaged rate did not price claude-opus-5-5", tool)
		}
	}
	// A packaged rate keyed by tool and a downloaded rate keyed by maker are
	// one maker, not an ambiguity, and the newer downloaded list wins.
	both := append(PackagedRates(), downloadedList(t, toolsAt)...)
	got := Estimate(toolCall("claude-code", "claude-opus-5-5"), both)
	if got == nil || got.Source != LLMPricesSource {
		t.Fatalf("packaged and downloaded rates: %v", got)
	}
}

func TestModelListedByTwoMakersStaysUnpriced(t *testing.T) {
	rates := downloadedList(t, toolsAt)
	var twin Rate
	for _, r := range rates {
		if r.Model == "claude-opus-5-5" {
			twin = r
		}
	}
	twin.Provider = "google"
	if got := Estimate(toolCall("muse", "claude-opus-5-5"), append(rates, twin)); got != nil {
		t.Fatalf("a model two makers price was priced: %v", got)
	}
}

func TestUnlistedAliasStaysUnpriced(t *testing.T) {
	rates := downloadedList(t, toolsAt)
	for _, model := range []string{"opus", "my-gateway/claude-opus-5-5", "claude-opus"} {
		if got := Estimate(toolCall("muse", model), rates); got != nil {
			t.Errorf("%q priced by a loose match: %v", model, got)
		}
	}
}

func TestSubsetInputIsNeverChargedTwice(t *testing.T) {
	rates := downloadedList(t, toolsAt)
	var r Rate
	for _, x := range rates {
		if x.Model == "gpt-6-1-sol" {
			r = x
		}
	}
	// Muse and Codex count cached tokens inside input.
	o := Observation{Provider: "muse", Model: "gpt-6.1-sol", SourceTime: toolsAt, CacheSemantics: "subset",
		Raw: Tokens{Input: Ptr(1000), Output: Ptr(10), CacheRead: Ptr(800)}}
	n, err := Normalize(o)
	if err != nil {
		t.Fatal(err)
	}
	got := Estimate(n, rates)
	want := 200*r.InputNanosPerToken + 10*r.OutputNanosPerToken + 800**r.CacheReadNanosPerToken
	if got == nil || got.Nanos != want {
		t.Fatalf("subset estimate %v, want %d", got, want)
	}
}

func TestUndeclaredCacheAccountingWithCacheCountsStaysUnpriced(t *testing.T) {
	o := toolCall("some-future-tool", "claude-opus-5-5")
	o.CacheSemantics = ""
	o.Tokens.CacheRead = Ptr(5)
	if got := Estimate(o, downloadedList(t, toolsAt)); got != nil {
		t.Fatalf("priced cache counts whose meaning nobody declared: %v", got)
	}
}

// A Muse row recorded before its reader declared "subset" was stored as
// "separate" with no cache-write count: a later price list must not price it,
// since its input already includes the cached tokens.
func TestLegacyMuseRowStoredAsSeparateStaysUnpriced(t *testing.T) {
	s, status := enabledStore(t)
	s.now = func() time.Time { return toolsAt }
	o := observation(status.Epoch, "legacy-muse")
	o.Provider, o.Model, o.SourceTime, o.Lane = "muse", "claude-opus-5-5", toolsAt, "otel"
	o.CacheSemantics = "separate"
	o.Raw = Tokens{Input: Ptr(1000), Output: Ptr(10), CacheRead: Ptr(800)}
	if err := s.Record(o); err != nil {
		t.Fatal(err)
	}
	if _, priced, err := s.AddPriceList(downloadedList(t, toolsAt)); err != nil || priced != 0 {
		t.Fatalf("backfill priced %d (%v), want the legacy row left unpriced", priced, err)
	}
	if estimateOf(t, s, "legacy-muse") != nil {
		t.Fatal("legacy Muse row was priced as if cached tokens were extra")
	}
}
