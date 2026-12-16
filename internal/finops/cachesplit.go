package finops

import (
	"sort"
)

// A call recorded before its tool's cache split was kept stays unpriced when
// the only cache-write prices are per duration. The tool's own transcript
// still holds the split, so the worker reads it back and the store journals
// the split together with the estimate it makes, computed once with the price
// list in use. Replay applies the journaled amount and never re-prices.

// CacheSplitCall is a recorded call waiting for its cache split, with the
// identity and usage its transcript line must repeat exactly.
type CacheSplitCall struct {
	ObservationID string
	NativeID      string
	Model         string
	Tokens        Tokens // as the source reported them
}

// CacheSplitSource groups the calls one transcript recorded: a session's own
// file, or one of its subagents' when AgentID is set.
type CacheSplitSource struct {
	Provider  string
	SessionID string
	AgentID   string
	Calls     []CacheSplitCall
}

// CacheSplit is how many of a call's cache-write tokens used the 1-hour
// cache; the rest used the 5-minute one.
type CacheSplit struct {
	ObservationID string
	OneHour       int64
}

// cacheSplit is the journaled recovery: per observation id, the split and
// the estimate it produced with RateVersion.
type cacheSplit struct {
	RateVersion string                `json:"rate_version"`
	Source      string                `json:"source"`
	Calls       map[string]splitEntry `json:"calls"`
}
type splitEntry struct {
	OneHour int64 `json:"h"`
	Nanos   int64 `json:"n"`
	// CacheRead is the estimate's re-reading part; absent in entries
	// written before it was kept.
	CacheRead *int64 `json:"c,omitempty"`
}

// splitEntryBytes is the encoded size of one entry beside its id: quotes,
// colon, comma, braces, three keys and three 16-digit numbers.
const splitEntryBytes = 78

// splitChunks splits recovered splits into records that each fit the journal.
func splitChunks(entries map[string]splitEntry) []map[string]splitEntry {
	return journalChunks(entries, func(id string) int { return len(id) + splitEntryBytes })
}

// needsCacheSplit is a measured call that only a known cache split can price.
func needsCacheSplit(o Observation) bool {
	return o.Granularity == "call" && o.CacheSemantics == "separate" && o.Overlap == "" && o.NativeID != "" &&
		o.CacheWrite1h == nil && o.Estimate == nil && o.Tokens.CacheWrite != nil && *o.Tokens.CacheWrite > 0
}

// CacheSplitCandidates lists provider's unpriced calls still inside
// retention whose price depends on a cache split they lack, grouped by the
// transcript that recorded them and ordered for a stable pass.
func (s *Store) CacheSplitCandidates(epoch uint64, provider string) ([]CacheSplitSource, error) {
	var out []CacheSplitSource
	err := s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		if err = checkEpoch(st.Head.Control, epoch); err != nil {
			return err
		}
		cutoff := s.retentionCutoff()
		index := map[[2]string]int{}
		for id, o := range st.Observations {
			if o.Epoch != epoch || o.Provider != provider || o.SourceTime.Before(cutoff) || !needsCacheSplit(o) {
				continue
			}
			key := [2]string{o.SessionID, o.ParentID}
			i, ok := index[key]
			if !ok {
				i = len(out)
				index[key] = i
				out = append(out, CacheSplitSource{Provider: provider, SessionID: o.SessionID, AgentID: o.ParentID})
			}
			out[i].Calls = append(out[i].Calls, CacheSplitCall{ObservationID: id, NativeID: o.NativeID, Model: o.Model, Tokens: o.Raw})
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool {
		if out[i].SessionID != out[j].SessionID {
			return out[i].SessionID < out[j].SessionID
		}
		return out[i].AgentID < out[j].AgentID
	})
	for _, src := range out {
		sort.Slice(src.Calls, func(i, j int) bool { return src.Calls[i].ObservationID < src.Calls[j].ObservationID })
	}
	return out, err
}

// MatchCacheSplits finds each call's split among the calls a transcript
// reports. A transcript line matches only with the same message id, model
// and all four token counts, and Claude Code repeats a message id across
// lines and in resumed or forked files, so a call is matched only when every
// identical line carries a split and all of them agree. Anything else is
// skipped and stays unpriced.
func MatchCacheSplits(calls []CacheSplitCall, reported []Observation) []CacheSplit {
	byID := map[string][]Observation{}
	for _, r := range reported {
		if r.NativeID != "" {
			byID[r.NativeID] = append(byID[r.NativeID], r)
		}
	}
	var out []CacheSplit
	for _, c := range calls {
		if c.NativeID == "" {
			continue
		}
		var split *int64
		ambiguous := false
		for _, r := range byID[c.NativeID] {
			if r.Model != c.Model || !sameCount(r.Raw.Input, c.Tokens.Input) || !sameCount(r.Raw.Output, c.Tokens.Output) ||
				!sameCount(r.Raw.CacheRead, c.Tokens.CacheRead) || !sameCount(r.Raw.CacheWrite, c.Tokens.CacheWrite) {
				continue
			}
			if r.CacheWrite1h == nil || split != nil && *split != *r.CacheWrite1h {
				ambiguous = true
				break
			}
			split = r.CacheWrite1h
		}
		if split != nil && !ambiguous {
			out = append(out, CacheSplit{ObservationID: c.ObservationID, OneHour: *split})
		}
	}
	return out
}

func sameCount(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

// ApplyCacheSplits journals each recovered split whose call it prices with
// the downloaded price list in use, and reports how many it priced. A call
// that has an estimate or a split already, or that the list does not price,
// is left as it is; without a downloaded list nothing is journaled.
func (s *Store) ApplyCacheSplits(epoch uint64, splits []CacheSplit) (priced int, err error) {
	defer func() { s.noteFailure(err) }()
	err = s.withExistingLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		if err = checkEpoch(st.Head.Control, epoch); err != nil {
			return err
		}
		rates := st.Head.Control.Rates
		version := downloadedVersion(rates)
		if version == "" {
			return nil
		}
		source := ""
		pending := map[string]splitEntry{}
		for _, split := range splits {
			o, ok := st.Observations[split.ObservationID]
			if !ok || !needsCacheSplit(o) || split.OneHour < 0 || split.OneHour > *o.Tokens.CacheWrite {
				continue
			}
			o.CacheWrite1h = &split.OneHour
			if e := Estimate(o, rates); e != nil && e.RateVersion == version && e.Nanos <= MaxSafeInteger {
				pending[split.ObservationID] = splitEntry{OneHour: split.OneHour, Nanos: e.Nanos, CacheRead: e.CacheReadNanos}
				source = e.Source
			}
		}
		h := st.Head
		for _, chunk := range splitChunks(pending) {
			if h, err = s.append(h, transaction{Kind: "cache_split", CacheSplit: &cacheSplit{RateVersion: version, Source: source, Calls: chunk}}); err != nil {
				return err
			}
			priced += len(chunk)
		}
		return nil
	})
	return priced, err
}

// applyCacheSplit only fills: a call that has a split or an estimate keeps
// it, so replaying the journal any number of times gives the same state.
// Its checks are looser than needsCacheSplit because ApplyCacheSplits, the
// only writer, journals a call only after that check under the same lock.
func applyCacheSplit(st *state, c *cacheSplit) {
	for id, e := range c.Calls {
		o, ok := st.Observations[id]
		if !ok || o.CacheWrite1h != nil || o.Tokens.CacheWrite == nil || e.OneHour < 0 || e.OneHour > *o.Tokens.CacheWrite {
			continue
		}
		oneHour := e.OneHour
		o.CacheWrite1h = &oneHour
		if o.Estimate == nil {
			o.Estimate = &Money{Currency: "USD", Nanos: e.Nanos, Source: c.Source, RateVersion: c.RateVersion}
			if e.CacheRead != nil && *e.CacheRead >= 0 && *e.CacheRead <= e.Nanos {
				part := *e.CacheRead
				o.Estimate.CacheReadNanos = &part
			}
		}
		st.Observations[id] = o
	}
}
