package finops

import (
	_ "embed"
	"slices"
	"sync"
	"time"
)

// llm-prices-snapshot.json is LLMPricesSource exactly as downloaded at
// packagedSnapshotFetched. It is the offline price list, read by the same
// parser as a download, so the packaged prices can never disagree with
// llm-prices: a model the snapshot lacks is unpriced, never guessed.
//
//go:embed llm-prices-snapshot.json
var packagedSnapshot []byte

var packagedSnapshotFetched = time.Date(2026, 11, 27, 10, 16, 0, 0, time.UTC)

var packagedRates = sync.OnceValue(func() []Rate {
	rates, _, err := ParseLLMPrices(packagedSnapshot, packagedSnapshotFetched)
	if err != nil {
		panic("invalid packaged FinOps price snapshot: " + err.Error())
	}
	// A zero PublishedAt marks them packaged: any downloaded list covering a
	// time takes precedence, and the ledger can tell it holds no download.
	for i := range rates {
		rates[i].PublishedAt = time.Time{}
	}
	return rates
})

// PackagedRates returns the packaged llm-prices snapshot as rates. Anthropic
// rows carry the 5-minute and 1-hour cache-write prices the parser derives and
// no flat cache-write price, so a Claude cache write whose duration split is
// unknown stays unpriced.
//
// Ledgers keep a copy of these rows; maintenance swaps a ledger's copy for
// this one when they differ, so a new snapshot reprices what it can.
func PackagedRates() []Rate { return slices.Clone(packagedRates()) }

// packagedCurrent reports whether the packaged rows in rates for the models
// this binary's snapshot lists are exactly the snapshot's rows. A version
// names its content by digest, so the immutability key is enough to compare.
func packagedCurrent(rates []Rate) bool {
	want := PackagedRates()
	listed := listedModels(want)
	n := 0
	for _, r := range rates {
		if !r.PublishedAt.IsZero() || !listed[modelOf(r)] {
			continue
		}
		n++
		if !slices.ContainsFunc(want, func(w Rate) bool { return sameRate(w, r) }) {
			return false
		}
	}
	return n == len(want)
}
