package finops

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// priceList is a downloaded price list as journaled: the fields every row
// shares are written once, so a list of a few hundred models stays far
// inside one journal record.
type priceList struct {
	Version     string     `json:"version"`
	Source      string     `json:"source"`
	PublishedAt time.Time  `json:"published_at"`
	Rows        []priceRow `json:"rows"`
}
type priceRow struct {
	Provider   string     `json:"p"`
	Model      string     `json:"m"`
	From       *time.Time `json:"f,omitempty"` // nil: the list's earliest date
	Until      *time.Time `json:"u,omitempty"`
	Input      int64      `json:"i"`
	Output     int64      `json:"o"`
	CacheRead  *int64     `json:"r,omitempty"`
	CacheWrite *int64     `json:"w,omitempty"`
	Write5m    *int64     `json:"w5,omitempty"`
	Write1h    *int64     `json:"w1,omitempty"`
	MaxPrompt  *int64     `json:"c,omitempty"`
}

// backfill prices observations recorded while no rate covered them. It only
// ever fills an empty estimate, so replaying it cannot change one.
type backfill struct {
	RateVersion string           `json:"rate_version"`
	Source      string           `json:"source"`
	Nanos       map[string]int64 `json:"nanos"`
	// CacheRead holds each estimate's re-reading part, keyed like Nanos.
	// Records written before it was kept have none.
	CacheRead map[string]int64 `json:"cache_read,omitempty"`
}

// backfillBudget keeps each backfill record well inside MaxRecordBytes.
const backfillBudget = MaxRecordBytes / 2

// recordEnvelope is the journal record around a transaction: version,
// sequence and two hashes, with room to spare.
const recordEnvelope = 512

func compactPriceList(rates []Rate) *priceList {
	l := &priceList{Version: rates[0].Version, Source: rates[0].Source, PublishedAt: rates[0].PublishedAt}
	for _, r := range rates {
		var from *time.Time
		if !r.EffectiveAt.Equal(priceListFloor) {
			from = &r.EffectiveAt
		}
		l.Rows = append(l.Rows, priceRow{Provider: r.Provider, Model: r.Model, From: from, Until: r.Until, Input: r.InputNanosPerToken,
			Output: r.OutputNanosPerToken, CacheRead: r.CacheReadNanosPerToken, CacheWrite: r.CacheWriteNanosPerToken, MaxPrompt: r.MaxPromptTokens,
			Write5m: r.CacheWrite5mNanosPerToken, Write1h: r.CacheWrite1hNanosPerToken})
	}
	return l
}

func (l *priceList) rates() []Rate {
	out := make([]Rate, 0, len(l.Rows))
	for _, w := range l.Rows {
		from := priceListFloor
		if w.From != nil {
			from = *w.From
		}
		r := Rate{Version: l.Version, Provider: w.Provider, Model: w.Model, EffectiveAt: from, Until: w.Until, Source: l.Source, Currency: "USD",
			PublishedAt: l.PublishedAt, MaxPromptTokens: w.MaxPrompt}
		r.InputNanosPerToken, r.OutputNanosPerToken = w.Input, w.Output
		r.CacheReadNanosPerToken, r.CacheWriteNanosPerToken = w.CacheRead, w.CacheWrite
		r.CacheWrite5mNanosPerToken, r.CacheWrite1hNanosPerToken = w.Write5m, w.Write1h
		out = append(out, r)
	}
	return out
}

// rateModel is the model a rate prices: its maker and canonical model id.
type rateModel struct{ maker, model string }

func modelOf(r Rate) rateModel { return rateModel{rateMaker(r.Provider), canonicalModel(r.Model)} }

func listedModels(rates []Rate) map[rateModel]bool {
	out := make(map[rateModel]bool, len(rates))
	for _, r := range rates {
		out[modelOf(r)] = true
	}
	return out
}

// replaceRates swaps added in. Packaged rows (downloaded false) replace the
// packaged rows for the models they list, so a rate added with AddRates for
// another model is kept. A downloaded list is merged into the price history
// (mergeDownloaded). Rates swapped out are not needed to price anything:
// every estimate already made carries its own amount and version.
func replaceRates(existing, added []Rate, downloaded bool) []Rate {
	if downloaded {
		return mergeDownloaded(existing, added)
	}
	listed := listedModels(added)
	out := make([]Rate, 0, len(existing)+len(added))
	for _, r := range existing {
		if !r.PublishedAt.IsZero() || !listed[modelOf(r)] {
			out = append(out, r)
		}
	}
	return append(out, added...)
}

// mergeDownloaded makes added, a list fetched at added[0].PublishedAt, the
// prices from then on, and keeps what earlier lists said before then, so a
// call priced after the fact gets the price in effect when it was made.
// llm-prices dates some changes itself (from_date, to_date); a change it does
// not date counts from the first download that showed it, since OpenBox cannot
// know an earlier date and does not guess one. Per model:
//
//   - a model the list dates itself takes the list's rows, whatever an
//     earlier download inferred;
//   - an undated price equal to the one in effect at the fetch keeps the
//     history, its current row now naming the new list;
//   - an undated price that changed closes the old price at the fetch and
//     starts the new one there;
//   - a model the list no longer has keeps its history, closed at the fetch.
//
// The earliest known price of a model still reaches back to the list's
// floor, so a new install can price older calls. Packaged rows are kept.
func mergeDownloaded(existing, added []Rate) []Rate {
	fetched := added[0].PublishedAt
	out := make([]Rate, 0, len(existing)+len(added))
	earlier := map[rateModel][]Rate{}
	for _, r := range existing {
		if r.PublishedAt.IsZero() {
			out = append(out, r)
			continue
		}
		earlier[modelOf(r)] = append(earlier[modelOf(r)], r)
	}
	fresh := map[rateModel][]Rate{}
	var models []rateModel
	for _, r := range added {
		m := modelOf(r)
		if fresh[m] == nil {
			models = append(models, m)
		}
		fresh[m] = append(fresh[m], r)
	}
	for m := range earlier {
		if fresh[m] == nil {
			models = append(models, m)
		}
	}
	sort.Slice(models, func(i, j int) bool {
		if models[i].maker != models[j].maker {
			return models[i].maker < models[j].maker
		}
		return models[i].model < models[j].model
	})
	for _, m := range models {
		out = append(out, mergeModel(earlier[m], fresh[m], fetched)...)
	}
	return out
}

// mergeModel is one model's history after a list fetched at fetched.
func mergeModel(earlier, fresh []Rate, fetched time.Time) []Rate {
	switch {
	case len(earlier) == 0:
		return fresh
	case len(fresh) == 0:
		return closedAt(earlier, fetched)
	case len(fresh) > 1 || !fresh[0].EffectiveAt.Equal(priceListFloor) || fresh[0].Until != nil:
		return fresh
	}
	next := fresh[0]
	for i, r := range earlier {
		if !r.EffectiveAt.After(fetched) && (r.Until == nil || fetched.Before(*r.Until)) && samePrices(r, next) {
			kept := slices.Clone(earlier)
			next.EffectiveAt, next.Until = r.EffectiveAt, r.Until
			kept[i] = next
			return kept
		}
	}
	next.EffectiveAt = fetched
	return append(closedAt(earlier, fetched), next)
}

// closedAt is rows with every price ended by at.
func closedAt(rows []Rate, at time.Time) []Rate {
	out := make([]Rate, 0, len(rows))
	for _, r := range rows {
		if !r.EffectiveAt.Before(at) {
			continue
		}
		if r.Until == nil || r.Until.After(at) {
			end := at
			r.Until = &end
		}
		out = append(out, r)
	}
	return out
}

// samePrices compares what two rows charge, not which list they came from.
func samePrices(a, b Rate) bool {
	eq := func(x, y *int64) bool { return x == nil && y == nil || x != nil && y != nil && *x == *y }
	return a.Currency == b.Currency && a.InputNanosPerToken == b.InputNanosPerToken && a.OutputNanosPerToken == b.OutputNanosPerToken &&
		eq(a.CacheReadNanosPerToken, b.CacheReadNanosPerToken) && eq(a.CacheWriteNanosPerToken, b.CacheWriteNanosPerToken) &&
		eq(a.CacheWrite5mNanosPerToken, b.CacheWrite5mNanosPerToken) && eq(a.CacheWrite1hNanosPerToken, b.CacheWrite1hNanosPerToken) &&
		eq(a.MaxPromptTokens, b.MaxPromptTokens)
}

// pruneRates drops downloaded rows whose price ended before cutoff: no call
// kept within retention can need them. Packaged rows stay, so the ledger's
// copy keeps matching the binary's.
func pruneRates(rates []Rate, cutoff time.Time) []Rate {
	out := rates[:0:0]
	for _, r := range rates {
		if r.PublishedAt.IsZero() || r.Until == nil || r.Until.After(cutoff) {
			out = append(out, r)
		}
	}
	return out
}

// newestDownloaded is a row of the newest downloaded list in use.
func newestDownloaded(rates []Rate) (Rate, bool) {
	var newest Rate
	for _, r := range rates {
		if r.PublishedAt.After(newest.PublishedAt) {
			newest = r
		}
	}
	return newest, !newest.PublishedAt.IsZero()
}

// downloadedVersion is the version of the newest downloaded list, or "".
func downloadedVersion(rates []Rate) string {
	r, _ := newestDownloaded(rates)
	return r.Version
}

// sameContent compares the digest part of two list versions, so the same
// prices fetched on a later day are not a new list.
func sameContent(a, b string) bool {
	ia, ib := strings.LastIndexByte(a, '-'), strings.LastIndexByte(b, '-')
	return ia >= 0 && ib >= 0 && a[ia+1:] == b[ib+1:]
}

func validPriceList(rates []Rate) error {
	if len(rates) == 0 {
		return fmt.Errorf("%w: empty price list", ErrInvalid)
	}
	first := rates[0]
	for i, r := range rates {
		if r.Version != first.Version || r.Source != first.Source || !r.PublishedAt.Equal(first.PublishedAt) || r.PublishedAt.IsZero() ||
			!validID(r.Version) || !validID(r.Provider) || !validID(r.Model) || r.Currency != "USD" || r.EffectiveAt.IsZero() ||
			!strings.HasPrefix(r.Source, "https://") || r.InputNanosPerToken < 0 || r.OutputNanosPerToken < 0 {
			return fmt.Errorf("%w: price list row %d", ErrInvalid, i)
		}
		for _, other := range rates[:i] {
			if sameRate(other, r) {
				return fmt.Errorf("%w: price list repeats %s/%s", ErrInvalid, r.Provider, r.Model)
			}
		}
	}
	return nil
}

// AddPriceList makes rates, one downloaded list, the list new usage is priced
// with, unless the list in use already has the same prices. It first prices
// the observations that have no estimate yet (swapRates). It reports whether
// the list was stored and how many observations it priced.
func (s *Store) AddPriceList(rates []Rate) (stored bool, priced int, err error) {
	if err = validPriceList(rates); err != nil {
		return false, 0, err
	}
	version := rates[0].Version
	list := compactPriceList(rates)
	if b, err := json.Marshal(transaction{Kind: "price_list", PriceList: list}); err != nil || len(b) > MaxRecordBytes-recordEnvelope {
		return false, 0, fmt.Errorf("%w: a price list of %d rows does not fit one journal record", ErrInvalid, len(rates))
	}
	defer func() { s.noteFailure(err) }()
	// The common case, the same prices fetched again, reads only the head.
	unchanged := false
	if err = s.withExistingLock(func() error {
		h, err := s.loadHead()
		unchanged = err == nil && sameContent(downloadedVersion(h.Control.Rates), version)
		return err
	}); err != nil || unchanged {
		return false, 0, err
	}
	err = s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		if sameContent(downloadedVersion(st.Head.Control.Rates), version) {
			return nil
		}
		priced, err = s.swapRates(st, rates, true, &transaction{Kind: "price_list", PriceList: list})
		stored = err == nil
		return err
	})
	return stored, priced, err
}

// swapRates replaces one half of the rates in use with added (see
// replaceRates) and records it with swap, a transaction whose replay makes the
// same replacement; a nil swap records nothing, for rates already in use. It
// first prices every observation that has no estimate yet and that a row of
// added now prices; an estimate that exists is never changed. The backfill is
// written before swap, so a retry after a crash between the two finds the
// swap still due and finishes the backfill. The caller holds the store lock
// and passes the state it loaded under it. It reports how many observations
// it priced.
func (s *Store) swapRates(st state, added []Rate, downloaded bool, swap *transaction) (priced int, err error) {
	next := replaceRates(st.Head.Control.Rates, added, downloaded)
	versions := map[string]bool{}
	for _, r := range added {
		versions[r.Version] = true
	}
	// A backfill record names one version and source; the packaged rows
	// carry one per maker, so estimates are grouped by both.
	type origin struct{ version, source string }
	pending := map[origin]map[string]*Money{}
	for id, o := range st.Observations {
		if o.Estimate != nil {
			continue
		}
		if e := Estimate(o, next); e != nil && versions[e.RateVersion] && e.Nanos <= MaxSafeInteger {
			k := origin{e.RateVersion, e.Source}
			if pending[k] == nil {
				pending[k] = map[string]*Money{}
			}
			pending[k][id] = e
		}
	}
	origins := make([]origin, 0, len(pending))
	for k := range pending {
		origins = append(origins, k)
	}
	sort.Slice(origins, func(i, j int) bool {
		if origins[i].version != origins[j].version {
			return origins[i].version < origins[j].version
		}
		return origins[i].source < origins[j].source
	})
	h := st.Head
	for _, k := range origins {
		for _, chunk := range backfillChunks(pending[k]) {
			if h, err = s.append(h, transaction{Kind: "backfill", Backfill: backfillRecord(k.version, k.source, chunk)}); err != nil {
				return priced, err
			}
			priced += len(chunk)
		}
	}
	if swap != nil {
		_, err = s.append(h, *swap)
	}
	return priced, err
}

// refreshPackagedRates brings a ledger up to the packaged rows this binary
// embeds and prices the observations they price that have no estimate yet.
// The rows are swapped (and journaled) only when the ledger's copy differs.
// The backfill runs either way: a ledger with no checkpoint takes its packaged
// rows from the replaying binary, so calls an older binary recorded unpriced
// sit beside rows that already look current. Once priced, an observation is
// never considered again, so a later pass appends nothing. It reports whether
// it changed the ledger. The caller holds the store lock.
func (s *Store) refreshPackagedRates(st state) (bool, error) {
	packaged := PackagedRates()
	var swap *transaction
	if !packagedCurrent(st.Head.Control.Rates) {
		swap = &transaction{Kind: "packaged_rates", PackagedRates: compactPriceList(packaged)}
	}
	priced, err := s.swapRates(st, packaged, false, swap)
	return err == nil && (swap != nil || priced > 0), err
}

// backfillChunks splits estimates into records that each fit the journal.
// Each id is written twice, beside its total and beside its re-reading part.
func backfillChunks(estimates map[string]*Money) []map[string]*Money {
	return journalChunks(estimates, func(id string) int { return 2 * (len(id) + 24) }) // quotes, colon, comma and a 16-digit amount, twice
}

func backfillRecord(version, source string, estimates map[string]*Money) *backfill {
	b := &backfill{RateVersion: version, Source: source, Nanos: map[string]int64{}, CacheRead: map[string]int64{}}
	for id, e := range estimates {
		b.Nanos[id] = e.Nanos
		if e.CacheReadNanos != nil {
			b.CacheRead[id] = *e.CacheReadNanos
		}
	}
	return b
}

// journalChunks splits values keyed by observation id into maps that each
// fit one journal record, given the encoded size of a value with its key's
// quotes, colon and comma.
func journalChunks[V any](values map[string]V, entryBytes func(id string) int) []map[string]V {
	ids := make([]string, 0, len(values))
	for id := range values {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var chunks []map[string]V
	size := backfillBudget
	for _, id := range ids {
		entry := entryBytes(id)
		if size+entry > backfillBudget {
			chunks = append(chunks, map[string]V{})
			size = 0
		}
		chunks[len(chunks)-1][id] = values[id]
		size += entry
	}
	return chunks
}

func applyBackfill(st *state, b *backfill) {
	for id, n := range b.Nanos {
		o, ok := st.Observations[id]
		if !ok || o.Estimate != nil {
			continue
		}
		o.Estimate = &Money{Currency: "USD", Nanos: n, Source: b.Source, RateVersion: b.RateVersion}
		if part, ok := b.CacheRead[id]; ok && part >= 0 && part <= n {
			o.Estimate.CacheReadNanos = &part
		}
		st.Observations[id] = o
	}
}

// PriceListInUse describes the downloaded list new usage is priced with;
// Version is empty while only the packaged prices are in use.
func (s *Store) PriceListInUse() (PriceListReport, error) {
	var out PriceListReport
	err := s.withExistingLock(func() error {
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		newest, ok := newestDownloaded(h.Control.Rates)
		if !ok {
			return nil
		}
		published := newest.PublishedAt
		out.Version, out.Source, out.PublishedAt = newest.Version, newest.Source, &published
		for _, r := range h.Control.Rates {
			if r.PublishedAt.Equal(published) {
				out.Rows++
			}
		}
		return nil
	})
	return out, err
}
