package finops

import (
	"encoding/json"
	"slices"
	"sort"
)

func canonicalKey(o Observation) string {
	key := o.CanonicalID
	if key == "" {
		key = o.NativeID
	}
	if key == "" {
		key = o.ID
	}
	if o.SessionRef != "" {
		key = o.SessionRef + "\x00" + key
	}
	return o.Provider + "\x00" + o.Project + "\x00" + o.SessionID + "\x00" + key
}
func sameUsage(a, b Observation) bool {
	aa, _ := json.Marshal(a.Raw)
	bb, _ := json.Marshal(b.Raw)
	ar, _ := json.Marshal(a.Reported)
	br, _ := json.Marshal(b.Reported)
	return string(aa) == string(bb) && string(ar) == string(br) && a.Model == b.Model && a.CacheSemantics == b.CacheSemantics
}
func generation(o Observation) string {
	if o.Generation != nil {
		return o.Generation.Generation
	}
	return ""
}
func preferable(a, b Observation) bool {
	if a.Supersedes == b.ID {
		return true
	}
	if a.MeasurementState == "complete" && b.MeasurementState == "partial" {
		return true
	}
	return generation(a) == generation(b) && a.MeasurementRevision > b.MeasurementRevision
}

// rollupScope is where a turn or window rollup and the call detail it may
// duplicate meet: whether the rollup counts depends on the calls in this scope.
func rollupScope(o Observation) string {
	return o.Provider + "\x00" + o.Project + "\x00" + o.SessionID + "\x00" + o.Purpose + "\x00" + o.SessionRef
}

// overlapCall reports whether a call proves its window or turn exists, and so
// makes a rollup over the same window or turn uncertain. Conflicting
// revisions still prove it; a rollup must not silently resolve that conflict.
// Unmatched alternative sources cannot suppress the authoritative measurement.
func overlapCall(u ReceiptUnit) bool {
	return u.Granularity == "call" && (u.Accounting == "additive" || slices.Contains(u.Issues, "conflicting_canonical_observations"))
}

// countableRollup reports whether a turn or window rollup would count unless
// call detail overlaps it. One already uncertain on its own never counts.
func countableRollup(u ReceiptUnit) bool {
	return (u.Granularity == "turn" || u.Granularity == "window") && u.Accounting == "additive"
}

// baseUnits picks each canonical unit's winning observation and its
// accounting before rollups are checked against call detail.
func baseUnits(st state) []ReceiptUnit {
	groups := map[string][]Observation{}
	for _, o := range st.Observations {
		groups[canonicalKey(o)] = append(groups[canonicalKey(o)], o)
	}
	units := make([]ReceiptUnit, 0, len(groups))
	for key, group := range groups {
		sort.Slice(group, func(i, j int) bool { return group[i].ID < group[j].ID })
		winner := group[0]
		for _, o := range group[1:] {
			if preferable(o, winner) {
				winner = o
			}
		}
		conflict := false
		for _, o := range group {
			if o.ID != winner.ID && !preferable(winner, o) && !sameUsage(winner, o) {
				conflict = true
			}
		}
		accounting := "additive"
		if winner.Granularity == "session" {
			accounting = "session_aggregate"
		}
		if winner.Overlap != "" || conflict {
			accounting = "uncertain"
		}
		if conflict {
			winner.Issues = append(winner.Issues, "conflicting_canonical_observations")
		}
		var allocation *Allocation
		if a, ok := st.Allocations[key]; ok {
			copy := a
			allocation = &copy
		}
		units = append(units, ReceiptUnit{Observation: winner, Allocation: allocation, Accounting: accounting})
	}
	return units
}
func canonicalUnits(st state) []ReceiptUnit {
	units := baseUnits(st)
	// Rollups never add to finer measurements from the same proven window.
	calls := map[string]bool{}
	windows := map[string]bool{}
	turns := map[string]bool{}
	for _, u := range units {
		if overlapCall(u) {
			key := rollupScope(u.Observation)
			calls[key] = true
			if u.WindowID != "" {
				windows[key+"\x00"+u.WindowID] = true
			}
			if u.TurnID != "" {
				turns[key+"\x00"+u.TurnID] = true
			}
		}
	}
	for i := range units {
		a := &units[i]
		if a.Granularity != "turn" && a.Granularity != "window" {
			continue
		}
		key := rollupScope(a.Observation)
		if a.WindowID != "" && windows[key+"\x00"+a.WindowID] || a.TurnID != "" && turns[key+"\x00"+a.TurnID] || a.TurnID == "" && a.WindowID == "" && calls[key] {
			a.Accounting = "uncertain"
			a.Issues = append(a.Issues, "rollup_overlaps_call_detail")
		}
	}
	sort.Slice(units, func(i, j int) bool {
		if units[i].SourceTime.Equal(units[j].SourceTime) {
			return units[i].ID < units[j].ID
		}
		return units[i].SourceTime.Before(units[j].SourceTime)
	})
	return units
}
func addTotal(t *Totals, o Observation) {
	t.Units++
	if o.Tokens.Total == nil {
		t.UnknownUnits++
	}
	dst := []**int64{&t.Tokens.Input, &t.Tokens.Output, &t.Tokens.CacheRead, &t.Tokens.CacheWrite, &t.Tokens.Reasoning, &t.Tokens.Total}
	for i, p := range dimensions(o.Tokens) {
		if p != nil {
			if *dst[i] == nil {
				*dst[i] = Ptr(0)
			}
			**dst[i] += *p
		}
	}
	if o.Estimate != nil && o.Estimate.Currency == "USD" {
		t.PricedUnits++
		t.EstimatedUSDNanos += o.Estimate.Nanos
	} else {
		t.UnpricedUnits++
	}
	if o.Reported != nil {
		if t.Reported == nil {
			t.Reported = map[string]int64{}
		}
		t.Reported[o.Reported.Currency] += o.Reported.Nanos
	}
}
