package finops

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// LLMPricesSource is the documented price-history API of
// https://github.com/simonw/llm-prices: USD per million tokens, each row
// valid from from_date (inclusive) to to_date (exclusive).
const LLMPricesSource = "https://www.llm-prices.com/historical-v1.json"

// MaxPriceListBytes bounds a downloaded price list; the real one is ~50 KB.
const MaxPriceListBytes = 1 << 20

// maxDollarsPerMillion rejects a price no real model charges, so a broken
// list cannot inflate every estimate made while it is current.
const maxDollarsPerMillion = 10000

// A row with no from_date is the earliest price known for the model.
var priceListFloor = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

// Rates are keyed by the model's maker as the list names it ("anthropic",
// "openai", ...), not by the tool that calls the model: Estimate matches a
// model whatever tool reports the call, so a new tool needs no price change.
// anthropicMaker is the one maker whose cache-write prices are derived.
const anthropicMaker = "anthropic"

// "gpt-6.1-sol-272k" is the price above 272k prompt tokens of "gpt-6.1-sol".
var tierSuffix = regexp.MustCompile(`^(.+)-(\d{1,6})k$`)

// promptTier splits a size row's id into its model and the prompt size its
// price starts above.
func promptTier(id string) (model string, above int64, ok bool) {
	m := tierSuffix.FindStringSubmatch(id)
	if m == nil {
		return "", 0, false
	}
	n, err := strconv.ParseInt(m[2], 10, 64)
	return m[1], n * 1000, err == nil
}

// PriceListParser changes whenever ParseLLMPrices reads more from the same
// list, so a list that did not change is downloaded and read again.
const PriceListParser = 2

type priceListRow struct {
	ID          string       `json:"id"`
	Vendor      string       `json:"vendor"`
	Input       *json.Number `json:"input"`
	Output      *json.Number `json:"output"`
	InputCached *json.Number `json:"input_cached"`
	FromDate    *string      `json:"from_date"`
	ToDate      *string      `json:"to_date"`
}

// ParseLLMPrices converts an llm-prices historical-v1.json body into rates
// for every model maker it lists. A row that cannot be priced exactly (a
// missing or sub-nano price, an id two spellings disagree on, an unusable
// maker name) is left out so its model, or its prompt size, stays unpriced; a
// row that is malformed rejects the whole list, which keeps the last good one in
// use. digest covers only the converted rows.
func ParseLLMPrices(body []byte, fetchedAt time.Time) ([]Rate, string, error) {
	if len(body) > MaxPriceListBytes {
		return nil, "", fmt.Errorf("%w: price list is larger than %d bytes", ErrInvalid, MaxPriceListBytes)
	}
	var doc struct {
		Prices *[]priceListRow `json:"prices"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil || doc.Prices == nil {
		return nil, "", fmt.Errorf("%w: not an llm-prices price list", ErrInvalid)
	}
	type modelKey struct{ tool, model string }
	type rowKey struct {
		modelKey
		from time.Time
	}
	var rows []Rate
	spellings := map[modelKey]map[string]bool{}
	seen := map[rowKey]Rate{}
	// ambiguous models have two different prices for one date; they stay unpriced.
	ambiguous := map[modelKey]bool{}
	// bounds are the sizes at which a model's price changes, also where the
	// price for the larger size can't be used.
	bounds := map[modelKey][]int64{}
	for _, p := range *doc.Prices {
		maker := strings.ToLower(strings.TrimSpace(p.Vendor))
		if !validID(maker) {
			continue
		}
		r, keep, err := convertPriceRow(p, maker)
		if err != nil {
			return nil, "", err
		}
		if model, above, ok := promptTier(r.Model); ok {
			bounds[modelKey{maker, model}] = append(bounds[modelKey{maker, model}], above)
		}
		if !keep {
			continue
		}
		key := modelKey{maker, r.Model}
		at := rowKey{key, r.EffectiveAt}
		if first, dup := seen[at]; dup {
			if !reflect.DeepEqual(first, r) {
				ambiguous[key] = true
			}
			continue
		}
		seen[at] = r
		if spellings[key] == nil {
			spellings[key] = map[string]bool{}
		}
		spellings[key][p.ID] = true
		rows = append(rows, r)
	}
	var rates []Rate
	for _, r := range rows {
		key := modelKey{r.Provider, r.Model}
		if len(spellings[key]) > 1 || ambiguous[key] {
			continue
		}
		// A row's price ends where the model's next larger size begins.
		model, above, tier := promptTier(r.Model)
		if !tier {
			model, above = r.Model, 0
		}
		for _, n := range bounds[modelKey{r.Provider, model}] {
			if n > above && (r.MaxPromptTokens == nil || n < *r.MaxPromptTokens) {
				r.MaxPromptTokens = Ptr(n)
			}
		}
		rates = append(rates, r)
	}
	if len(rates) == 0 {
		return nil, "", fmt.Errorf("%w: price list has no usable prices", ErrInvalid)
	}
	sort.Slice(rates, func(i, j int) bool {
		a, b := rates[i], rates[j]
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		if a.Model != b.Model {
			return a.Model < b.Model
		}
		return a.EffectiveAt.Before(b.EffectiveAt)
	})
	canonical, err := json.Marshal(rates)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(canonical)
	digest := hex.EncodeToString(sum[:])
	version := "llm-prices-" + fetchedAt.UTC().Format("20060102") + "-" + digest[:12]
	for i := range rates {
		rates[i].Version = version
		rates[i].PublishedAt = fetchedAt.UTC()
	}
	return rates, digest, nil
}

// convertPriceRow returns keep=false for a row that is well formed but cannot
// be priced exactly.
func convertPriceRow(p priceListRow, tool string) (Rate, bool, error) {
	invalid := func(why string) (Rate, bool, error) {
		return Rate{}, false, fmt.Errorf("%w: price list row %q: %s", ErrInvalid, p.ID, why)
	}
	if strings.TrimSpace(p.ID) == "" {
		return invalid("no model id")
	}
	r := Rate{Provider: tool, Model: canonicalModel(p.ID), EffectiveAt: priceListFloor, Source: LLMPricesSource, Currency: "USD"}
	if p.FromDate != nil {
		d, err := time.Parse(time.DateOnly, *p.FromDate)
		if err != nil {
			return invalid("unreadable from_date")
		}
		r.EffectiveAt = d
	}
	if p.ToDate != nil {
		d, err := time.Parse(time.DateOnly, *p.ToDate)
		if err != nil {
			return invalid("unreadable to_date")
		}
		if !r.EffectiveAt.Before(d) {
			return invalid("from_date is not before to_date")
		}
		r.Until = &d
	}
	keep := true
	for _, f := range []struct {
		price    *json.Number
		required bool
		set      func(int64)
	}{
		{p.Input, true, func(n int64) { r.InputNanosPerToken = n }},
		{p.Output, true, func(n int64) { r.OutputNanosPerToken = n }},
		{p.InputCached, false, func(n int64) { r.CacheReadNanosPerToken = Ptr(n) }},
	} {
		if f.price == nil {
			keep = keep && !f.required
			continue
		}
		n, exact, err := nanosPerToken(*f.price)
		if err != nil {
			return invalid(err.Error())
		}
		if !exact {
			keep = false
			continue
		}
		f.set(n)
	}
	if tool == anthropicMaker {
		five, hour := cacheWritePrices(r.InputNanosPerToken)
		r.CacheWrite5mNanosPerToken, r.CacheWrite1hNanosPerToken = five, hour
	}
	return r, keep, nil
}

// cacheWritePrices derives Anthropic's cache-write prices, which the list
// does not carry, from the input price: 1.25x for the 5-minute cache and 2x
// for the 1-hour cache, as Anthropic publishes them. A 5-minute price that is
// not a whole number of billionths is left out rather than rounded.
func cacheWritePrices(input int64) (fiveMinute, oneHour *int64) {
	if input < 0 || input > math.MaxInt64/5 {
		return nil, nil
	}
	if input*5%4 == 0 {
		fiveMinute = Ptr(input * 5 / 4)
	}
	return fiveMinute, Ptr(input * 2)
}

// nanosPerToken converts dollars per million tokens to integer billionths of
// a dollar per token ($X/M = 1000·X). exact is false when that is not a whole
// number, which is never rounded.
func nanosPerToken(price json.Number) (int64, bool, error) {
	v, ok := new(big.Rat).SetString(string(price))
	if !ok {
		return 0, false, fmt.Errorf("unreadable price %q", price)
	}
	if v.Sign() < 0 || v.Cmp(big.NewRat(maxDollarsPerMillion, 1)) > 0 {
		return 0, false, fmt.Errorf("price %s is outside 0..%d per million tokens", price, maxDollarsPerMillion)
	}
	v.Mul(v, big.NewRat(1000, 1))
	if !v.IsInt() {
		return 0, false, nil
	}
	return v.Num().Int64(), true, nil
}
