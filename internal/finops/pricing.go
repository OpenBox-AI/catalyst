package finops

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

// Estimate requires a known model and complete known rate dimensions. It never
// combines reported and estimated costs and never changes the observation.
func Estimate(o Observation, rates []Rate) *Money {
	for _, issue := range o.Issues {
		if issue == "source_time_unreported" {
			return nil
		}
	}
	if o.Model == "" || o.Model == "unknown" || o.Model == "mixed" || o.Overlap != "" {
		return nil
	}
	// A rate matches by model whatever tool made the call. A model two makers
	// both price is ambiguous and stays unpriced rather than guessed.
	model := canonicalModel(o.Model)
	var selected *Rate
	maker := ""
	for i := range rates {
		r := &rates[i]
		if canonicalModel(r.Model) != model || r.Currency != "USD" || o.SourceTime.Before(r.EffectiveAt) || (r.Until != nil && !o.SourceTime.Before(*r.Until)) {
			continue
		}
		if m := rateMaker(r.Provider); maker == "" {
			maker = m
		} else if m != maker {
			return nil
		}
		if selected == nil || preferredRate(r, selected) {
			selected = r
		}
	}
	if selected == nil {
		return nil
	}
	r := selected
	if r.MaxPromptTokens != nil {
		prompt := promptTokens(o)
		if prompt == nil {
			return nil
		}
		if *prompt > *r.MaxPromptTokens {
			// Two requests together can look like one large prompt.
			if o.Granularity == "window" && o.Evidence != EvidenceSingleRequest {
				return nil
			}
			if r = largerPromptRate(rates, r, o.SourceTime, *prompt); r == nil {
				return nil
			}
		}
	}
	var total, cacheRead int64
	add := func(tokens *int64, rate *int64) bool {
		if tokens == nil {
			return false
		}
		if *tokens == 0 {
			return true
		}
		if rate == nil || *rate < 0 || *tokens > math.MaxInt64/(*rate+1) {
			return false
		}
		amount := *tokens * *rate
		if total > math.MaxInt64-amount {
			return false
		}
		total += amount
		return true
	}
	if !add(o.Tokens.Input, &r.InputNanosPerToken) || !add(o.Tokens.Output, &r.OutputNanosPerToken) {
		return nil
	}
	switch o.CacheSemantics {
	case "subset", "separate":
		before := total
		if !add(o.Tokens.CacheRead, r.CacheReadNanosPerToken) {
			return nil
		}
		cacheRead = total - before
		if o.CacheSemantics == "subset" {
			break
		}
		// A known split prices each cache duration at its own price; without
		// one only a flat price for any duration applies.
		if h, w := o.CacheWrite1h, o.Tokens.CacheWrite; h != nil && w != nil && *h >= 0 && *h <= *w {
			fiveMinute := *w - *h
			if !add(&fiveMinute, r.CacheWrite5mNanosPerToken) || !add(h, r.CacheWrite1hNanosPerToken) {
				return nil
			}
		} else if !add(w, r.CacheWriteNanosPerToken) {
			return nil
		}
	default:
		if o.Tokens.CacheRead != nil || o.Tokens.CacheWrite != nil {
			return nil
		}
	}
	return &Money{Currency: "USD", Nanos: total, Source: r.Source, RateVersion: r.Version, CacheReadNanos: &cacheRead}
}

// EvidenceSingleRequest marks a window of usage known to be one request, so its
// prompt size is that request's. Windows recorded before it was kept stay
// unpriced above the limit: nobody can tell any more.
const EvidenceSingleRequest = "single_request"

// largerPromptRate is the row that prices a prompt above base's limit: the
// size row that covers it. A list that moved its sizes leaves rows of both
// kinds, so the one that follows base's own limit most closely wins. Size rows keep the list's
// own id ("gpt-6-1-sol-272k"), so an older binary, which matches a call by its
// model id alone, never charges a small prompt their price. They must come
// from the same kind of list as base, downloaded or packaged: a packaged price
// never fills in for what a download does not have. nil means the list has no
// price for that size.
func largerPromptRate(rates []Rate, base *Rate, at time.Time, prompt int64) *Rate {
	model, maker := canonicalModel(base.Model), rateMaker(base.Provider)
	var selected *Rate
	var bound int64
	for i := range rates {
		r := &rates[i]
		of, above, ok := promptTier(canonicalModel(r.Model))
		if !ok || of != model || above < *base.MaxPromptTokens || above >= prompt || r.MaxPromptTokens != nil && prompt > *r.MaxPromptTokens || rateMaker(r.Provider) != maker || r.Currency != "USD" ||
			r.PublishedAt.IsZero() != base.PublishedAt.IsZero() || at.Before(r.EffectiveAt) || (r.Until != nil && !at.Before(*r.Until)) {
			continue
		}
		if selected == nil || above < bound || above == bound && preferredRate(r, selected) {
			selected, bound = r, above
		}
	}
	return selected
}

// cacheReadPart is a priced unit's re-reading cost, or nil when it is not
// known. An estimate recorded before the part was kept is filled only while
// the rate it was computed with is still in use and gives the same total.
func cacheReadPart(o Observation, rates []Rate) *int64 {
	e := o.Estimate
	if e == nil || e.Currency != "USD" {
		return nil
	}
	if e.CacheReadNanos != nil {
		return e.CacheReadNanos
	}
	if o.Tokens.CacheRead == nil || *o.Tokens.CacheRead == 0 {
		return Ptr(0)
	}
	if e.RateVersion == "" {
		return nil
	}
	unpriced := o
	unpriced.Estimate = nil
	if again := Estimate(unpriced, rates); again != nil && again.RateVersion == e.RateVersion && again.Nanos == e.Nanos {
		return again.CacheReadNanos
	}
	return nil
}

// rateMaker is the maker a rate prices. Packaged rates predate maker keys
// and name the tool instead; those two names are fixed aliases.
func rateMaker(provider string) string {
	switch provider {
	case "claude-code":
		return anthropicMaker
	case "codex":
		return "openai"
	}
	return provider
}

// AddRates journals immutable, externally verified rate snapshots. A version
// cannot be reused with changed data; existing observations keep their valuation.
func (s *Store) AddRates(rates []Rate) error {
	return s.withLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		for _, r := range rates {
			if !validID(r.Version) || !validID(r.Provider) || !validID(r.Model) || r.Currency != "USD" || r.EffectiveAt.IsZero() || !strings.HasPrefix(r.Source, "https://") || r.InputNanosPerToken < 0 || r.OutputNanosPerToken < 0 {
				return ErrInvalid
			}
			for _, old := range st.Rates {
				if sameRate(old, r) {
					return fmt.Errorf("%w: immutable rate already exists", ErrConflict)
				}
			}
		}
		_, err = s.append(st.Head, transaction{Kind: "rates", Rates: rates})
		return err
	})
}

func uniqueRates(existing, added []Rate) []Rate {
	for _, r := range added {
		found := false
		for _, old := range existing {
			if sameRate(old, r) {
				found = true
				break
			}
		}
		if !found {
			existing = append(existing, r)
		}
	}
	return existing
}

// sameRate is the immutability key: one price list may hold several dated
// rows for a model, and each is its own rate.
func sameRate(a, b Rate) bool {
	return a.Version == b.Version && a.Provider == b.Provider && a.Model == b.Model && a.EffectiveAt.Equal(b.EffectiveAt)
}

// preferredRate orders matching rates: a newer downloaded list, then the
// later effective date, then the greater version, so the choice never
// depends on the order rates were stored in.
func preferredRate(a, b *Rate) bool {
	if !a.PublishedAt.Equal(b.PublishedAt) {
		return a.PublishedAt.After(b.PublishedAt)
	}
	if !a.EffectiveAt.Equal(b.EffectiveAt) {
		return a.EffectiveAt.After(b.EffectiveAt)
	}
	return a.Version > b.Version
}

var datedModelSuffix = regexp.MustCompile(`-\d{8}$`)

// canonicalModel lets "claude-sonnet-5.5" and a dated "claude-sonnet-5-5-20261101"
// name the same model. Nothing looser is matched: an unmatched model stays unpriced.
// The one exception is a model the price list names in another word order.
func canonicalModel(id string) string {
	id = strings.ReplaceAll(datedModelSuffix.ReplaceAllString(strings.ToLower(id), ""), ".", "-")
	if id == "claude-4-5-haiku" {
		return "claude-haiku-4-5"
	}
	return id
}

// promptTokens is everything the model read for the call, which is what a
// size tier is measured on. For subset semantics Normalize has already moved
// cached input out of Input, so it is added back.
func promptTokens(o Observation) *int64 {
	switch o.CacheSemantics {
	case "separate":
		return addKnown(o.Tokens.Input, o.Tokens.CacheRead, o.Tokens.CacheWrite)
	case "subset":
		return addKnown(o.Tokens.Input, o.Tokens.CacheRead)
	default:
		return o.Tokens.Input
	}
}
