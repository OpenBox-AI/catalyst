package finops

import (
	"slices"
	"strings"
	"time"
)

// aggregate is the daily total of usage whose raw detail aged out of
// retention. It carries every number a Summary reports for those units, keyed
// so that every Summary filter and grouping except session still applies
// after the detail is gone. Activity is kept only for labelled usage; folds
// written before it was kept, and unlabelled usage, group as "aggregated".
type aggregate struct {
	Day               string    `json:"day"`
	Start             time.Time `json:"start"`
	Project           string    `json:"project"`
	Label             string    `json:"label,omitempty"`
	Provider          string    `json:"provider"`
	Model             string    `json:"model"`
	Purpose           string    `json:"purpose"`
	WorkType          string    `json:"work_type"`
	WorkItemID        string    `json:"work_item_id,omitempty"`
	Activity          string    `json:"activity,omitempty"`
	Accounting        string    `json:"accounting"`
	Currency          string    `json:"currency,omitempty"`
	Units             int64     `json:"units"`
	UnknownUnits      int64     `json:"unknown_units"`
	PricedUnits       int64     `json:"priced_units"`
	Tokens            Tokens    `json:"tokens"`
	EstimatedUSDNanos *int64    `json:"estimated_usd_nanos,omitempty"`
	ReportedNanos     *int64    `json:"reported_nanos,omitempty"`
	// The re-reading part and whole estimate of the SplitRecordedUnits
	// priced units whose part was known when they were folded.
	EstimatedCacheReadUSDNanos *int64 `json:"estimated_cache_read_usd_nanos,omitempty"`
	SplitRecordedUSDNanos      *int64 `json:"split_recorded_usd_nanos,omitempty"`
	SplitRecordedUnits         int64  `json:"split_recorded_units,omitempty"`
}

// AggregatedGroup is the Summary group key that holds aggregated usage when
// grouping by session, and aggregated usage with no labelled activity when
// grouping by activity: daily aggregates carry no session.
const AggregatedGroup = "aggregated"

func addCount(dst **int64, n int64) error {
	if *dst == nil {
		*dst = Ptr(0)
	}
	sum, err := numericAdd(**dst, n)
	if err != nil {
		return err
	}
	**dst = sum
	return nil
}

// foldUnit adds one canonical unit to the aggregate for its local day. Day is
// the civil date in loc, the same boundary Summary uses for day grouping.
func foldUnit(aggregates map[string]aggregate, u ReceiptUnit, workType, label string, loc *time.Location, rates []Rate) error {
	local := u.SourceTime.In(loc)
	y, m, d := local.Date()
	itemID, activity := "", ""
	if u.Allocation != nil {
		itemID = u.Allocation.WorkItemID
		if labelledActivity(u.Allocation.Activity) {
			activity = u.Allocation.Activity
		}
	}
	currency := ""
	if u.Reported != nil {
		currency = u.Reported.Currency
	}
	day := local.Format("2006-01-02")
	parts := []string{day, u.Project, u.Provider, u.Model, u.Purpose, workType, itemID, u.Accounting, currency}
	// Usage with no labelled activity keeps the key it always had, so it
	// still folds into aggregates written before activity was kept.
	if activity != "" {
		parts = append(parts, activity)
	}
	key := digest([]byte(strings.Join(parts, "\x00")))
	a, ok := aggregates[key]
	if !ok {
		a = aggregate{Day: day, Start: time.Date(y, m, d, 0, 0, 0, 0, loc).UTC(), Project: u.Project, Provider: u.Provider, Model: u.Model, Purpose: u.Purpose, WorkType: workType, WorkItemID: itemID, Activity: activity, Accounting: u.Accounting, Currency: currency}
	}
	if a.Label == "" || label != "" && label < a.Label {
		a.Label = label
	}
	var err error
	if a.Units, err = numericAdd(a.Units, 1); err != nil {
		return err
	}
	if u.Tokens.Total == nil {
		a.UnknownUnits++
	}
	dst := []**int64{&a.Tokens.Input, &a.Tokens.Output, &a.Tokens.CacheRead, &a.Tokens.CacheWrite, &a.Tokens.Reasoning, &a.Tokens.Total}
	for i, p := range dimensions(u.Tokens) {
		if p != nil {
			if err = addCount(dst[i], *p); err != nil {
				return err
			}
		}
	}
	if u.Estimate != nil && u.Estimate.Currency == "USD" {
		a.PricedUnits++
		if err = addCount(&a.EstimatedUSDNanos, u.Estimate.Nanos); err != nil {
			return err
		}
		if part := cacheReadPart(u.Observation, rates); part != nil {
			a.SplitRecordedUnits++
			if err = addCount(&a.EstimatedCacheReadUSDNanos, *part); err != nil {
				return err
			}
			if err = addCount(&a.SplitRecordedUSDNanos, u.Estimate.Nanos); err != nil {
				return err
			}
		}
	}
	if u.Reported != nil {
		if err = addCount(&a.ReportedNanos, u.Reported.Nanos); err != nil {
			return err
		}
	}
	aggregates[key] = a
	return nil
}

// survivingItem follows a work item's merge chain to the item that now owns
// its usage. Aggregates keep the item they were folded under, so a later
// merge is applied when they are read rather than rewritten.
func survivingItem(items map[string]WorkItem, id string) string {
	for n := 0; id != "" && n < 20; n++ {
		item, ok := items[id]
		if !ok || item.AliasOf == "" {
			break
		}
		id = item.AliasOf
	}
	return id
}

// aggregatedItems lists every work item an aggregate still references, with
// the merge targets they alias, so their labels outlive the raw detail.
func aggregatedItems(st state) map[string]bool {
	out := map[string]bool{}
	for _, a := range st.Aggregates {
		id := a.WorkItemID
		for n := 0; id != "" && !out[id] && n < 20; n++ {
			out[id] = true
			id = st.Items[id].AliasOf
		}
	}
	return out
}

// aggregateExpired reports whether a whole aggregated day is older than cutoff.
func aggregateExpired(a aggregate, cutoff time.Time) bool {
	return !a.Start.AddDate(0, 0, 1).After(cutoff)
}

// foldTime is when a stored row starts to age. Rows are stamped at ingest, so
// this is their source time; a row stored before stamping existed with a
// source time far ahead of its recording ages from its recording instead, so
// it cannot hold its unit or group back until that future date.
func foldTime(o Observation) time.Time {
	if !o.ObservedAt.IsZero() && o.SourceTime.After(o.ObservedAt.Add(sourceTimeTolerance)) && !slices.Contains(o.Issues, "source_time_after_recording") {
		return o.ObservedAt
	}
	return o.SourceTime
}

// expiredUnits returns the canonical keys whose every observation is older
// than cutoff. A canonical unit is folded and pruned whole: pruning only some
// of its observations would let a surviving one be counted a second time.
//
// A turn or window rollup counts only while no call detail it overlaps
// survives (canonicalUnits), so folding those calls first would turn the
// rollup into additive usage. A rollup that could count therefore folds
// together with the calls sharing its window or turn, once the newest of them
// has expired; only such a rollup with neither ID is tied to every call in its
// scope. A rollup that is uncertain on its own holds nothing back.
func expiredUnits(st state, cutoff time.Time) map[string]bool {
	parent := map[string]string{}
	var find func(string) string
	find = func(k string) string {
		if parent[k] == "" || parent[k] == k {
			parent[k] = k
			return k
		}
		root := find(parent[k])
		parent[k] = root
		return root
	}
	union := func(a, b string) { parent[find(a)] = find(b) }
	newest := map[string]time.Time{}
	for _, o := range st.Observations {
		key := canonicalKey(o)
		if t, ok := newest[key]; !ok || foldTime(o).After(t) {
			newest[key] = foldTime(o)
		}
	}
	units := baseUnits(st)
	callsByScope := map[string][]string{}
	callsByWindow := map[string][]string{}
	callsByTurn := map[string][]string{}
	for _, u := range units {
		if !overlapCall(u) {
			continue
		}
		key, scope := canonicalKey(u.Observation), rollupScope(u.Observation)
		callsByScope[scope] = append(callsByScope[scope], key)
		if u.WindowID != "" {
			callsByWindow[scope+"\x00"+u.WindowID] = append(callsByWindow[scope+"\x00"+u.WindowID], key)
		}
		if u.TurnID != "" {
			callsByTurn[scope+"\x00"+u.TurnID] = append(callsByTurn[scope+"\x00"+u.TurnID], key)
		}
	}
	wholeScope := map[string]bool{}
	for _, r := range units {
		if !countableRollup(r) {
			continue
		}
		key, scope := canonicalKey(r.Observation), rollupScope(r.Observation)
		var linked []string
		if r.WindowID != "" {
			linked = append(linked, callsByWindow[scope+"\x00"+r.WindowID]...)
		}
		if r.TurnID != "" {
			linked = append(linked, callsByTurn[scope+"\x00"+r.TurnID]...)
		}
		if r.WindowID == "" && r.TurnID == "" && len(callsByScope[scope]) > 0 {
			linked = callsByScope[scope][:1]
			wholeScope[scope] = true
		}
		for _, call := range linked {
			union(key, call)
		}
	}
	// Tie each scope's calls together once, however many ID-less rollups it has.
	for scope := range wholeScope {
		calls := callsByScope[scope]
		for i := 1; i < len(calls); i++ {
			union(calls[i], calls[0])
		}
	}
	groupNewest := map[string]time.Time{}
	for key, t := range newest {
		root := find(key)
		if g, ok := groupNewest[root]; !ok || t.After(g) {
			groupNewest[root] = t
		}
	}
	out := map[string]bool{}
	for key := range newest {
		if groupNewest[find(key)].Before(cutoff) {
			out[key] = true
		}
	}
	return out
}
