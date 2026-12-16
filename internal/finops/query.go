package finops

import (
	"database/sql"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

func nullPtr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	return Ptr(n.Int64)
}
func mergeTotals(a *Totals, b Totals) error {
	if err := validateTotals(b); err != nil {
		return err
	}
	a.Units += b.Units
	a.UnknownUnits += b.UnknownUnits
	a.PricedUnits += b.PricedUnits
	a.UnpricedUnits += b.UnpricedUnits
	a.SplitUnrecordedUnits += b.SplitUnrecordedUnits
	var err error
	for _, f := range [][2]*int64{{&a.EstimatedUSDNanos, &b.EstimatedUSDNanos}, {&a.EstimatedCacheReadUSDNanos, &b.EstimatedCacheReadUSDNanos}, {&a.SplitRecordedUSDNanos, &b.SplitRecordedUSDNanos}} {
		if *f[0], err = numericAdd(*f[0], *f[1]); err != nil {
			return err
		}
	}
	dst := []**int64{&a.Tokens.Input, &a.Tokens.Output, &a.Tokens.CacheRead, &a.Tokens.CacheWrite, &a.Tokens.Reasoning, &a.Tokens.Total}
	for i, p := range dimensions(b.Tokens) {
		if p != nil {
			if *dst[i] == nil {
				*dst[i] = Ptr(0)
			}
			**dst[i], err = numericAdd(**dst[i], *p)
			if err != nil {
				return err
			}
		}
	}
	if a.Reported == nil {
		a.Reported = map[string]int64{}
	}
	for c, n := range b.Reported {
		a.Reported[c], err = numericAdd(a.Reported[c], n)
		if err != nil {
			return err
		}
	}
	return nil
}
func (v *view) summary(q Query) (Summary, error) {
	h := v.meta.Head
	out := Summary{Projects: v.meta.Projects, Version: Version, Epoch: h.Control.Epoch, Revision: h.Control.Revision, Sequence: h.Sequence, Partial: h.Control.Partial, EarliestAvailable: h.Control.Earliest, Groups: []Group{}}
	for _, t := range []*Totals{&out.Inclusive, &out.Coding, &out.Analysis, &out.Unassigned, &out.Uncertain, &out.SessionAggregates} {
		t.Reported = map[string]int64{}
	}
	where, args, err := v.where(q)
	if err != nil {
		return out, numericError(err)
	}
	group, err := groupColumn(q.GroupBy)
	if err != nil {
		return out, numericError(err)
	}
	rows, err := v.db.Query("SELECT purpose,accounting,item='',"+group+",currency,SUM(units),SUM(unknown_units),SUM(input),SUM(output),SUM(cache_read),SUM(cache_write),SUM(reasoning),SUM(total),SUM(priced_units),SUM(estimated),SUM(reported),SUM(cache_read_estimated),SUM(split_estimated),SUM(split_units) FROM finops_units"+where+" GROUP BY purpose,accounting,item='',"+group+",currency", args...)
	if err != nil {
		return out, numericError(err)
	}
	defer rows.Close()
	groups := map[string]Totals{}
	for rows.Next() {
		var purpose, accounting, key, currency string
		var unassigned bool
		var t Totals
		var dims [6]sql.NullInt64
		var est, reported, cacheRead, splitEstimated sql.NullInt64
		var splitUnits int
		if err = rows.Scan(&purpose, &accounting, &unassigned, &key, &currency, &t.Units, &t.UnknownUnits, &dims[0], &dims[1], &dims[2], &dims[3], &dims[4], &dims[5], &t.PricedUnits, &est, &reported, &cacheRead, &splitEstimated, &splitUnits); err != nil {
			return out, numericError(err)
		}
		t.Tokens = Tokens{Input: nullPtr(dims[0]), Output: nullPtr(dims[1]), CacheRead: nullPtr(dims[2]), CacheWrite: nullPtr(dims[3]), Reasoning: nullPtr(dims[4]), Total: nullPtr(dims[5])}
		t.UnpricedUnits = t.Units - t.PricedUnits
		t.EstimatedUSDNanos = est.Int64
		t.EstimatedCacheReadUSDNanos, t.SplitRecordedUSDNanos = cacheRead.Int64, splitEstimated.Int64
		t.SplitUnrecordedUnits = t.PricedUnits - splitUnits
		if reported.Valid && currency != "" {
			t.Reported = map[string]int64{currency: reported.Int64}
		}
		switch accounting {
		case "uncertain":
			if err = mergeTotals(&out.Uncertain, t); err != nil {
				return out, err
			}
		case "session_aggregate":
			if err = mergeTotals(&out.SessionAggregates, t); err != nil {
				return out, err
			}
		default:
			if purpose == "openbox_analysis" {
				if err = mergeTotals(&out.Analysis, t); err != nil {
					return out, err
				}
			} else {
				if err = mergeTotals(&out.Coding, t); err != nil {
					return out, err
				}
			}
			if unassigned && purpose == "coding" {
				if err = mergeTotals(&out.Unassigned, t); err != nil {
					return out, err
				}
			}
			if q.GroupBy != "" && (purpose == "coding" || q.Purpose == "openbox_analysis") {
				g := groups[key]
				if err = mergeTotals(&g, t); err != nil {
					return out, err
				}
				groups[key] = g
			}
		}
	}
	if err = mergeTotals(&out.Inclusive, out.Coding); err != nil {
		return out, err
	}
	if err = mergeTotals(&out.Inclusive, out.Analysis); err != nil {
		return out, err
	}
	if err = rows.Err(); err != nil {
		return out, numericError(err)
	}
	for key, t := range groups {
		if t.Reported == nil {
			t.Reported = map[string]int64{}
		}
		out.Groups = append(out.Groups, Group{Key: key, Totals: t})
	}
	sort.Slice(out.Groups, func(i, j int) bool { return out.Groups[i].Key < out.Groups[j].Key })
	rows.Close()
	out.Coverage, err = v.coverage(q)
	return out, err
}
func (s *Store) Summary(q Query) (Summary, error) {
	v, err := s.projection(q)
	if err != nil {
		return Summary{}, err
	}
	defer v.close()
	return v.summary(q)
}
func (s *Store) Items(q Query) (Items, error) {
	v, err := s.projection(q)
	if err != nil {
		return Items{}, err
	}
	defer v.close()
	out := Items{Version: Version, Epoch: v.meta.Head.Control.Epoch, Revision: v.meta.Head.Control.Revision, Sequence: v.meta.Head.Sequence, Items: []ItemSummary{}}
	where, args, err := v.where(q)
	if err != nil {
		return out, numericError(err)
	}
	restrict := q.Provider != "" || q.Model != "" || q.SessionID != "" || q.SessionRef != "" || q.Start != nil || q.End != nil || q.Activity != "" || q.Purpose != "" || q.WorkItemID != ""
	eligible := map[string]bool{}
	if restrict {
		rows, err := v.db.Query("SELECT DISTINCT item FROM finops_units"+where, args...)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return out, err
			}
			eligible[id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
	}
	text := strings.ToLower(strings.TrimSpace(q.Text))
	candidates := []WorkItem{}
	for _, item := range v.meta.Items {
		if text != "" && !strings.Contains(strings.ToLower(item.Title), text) {
			continue
		}
		if q.SessionRef != "" {
			if _, member := item.Memberships[q.SessionRef]; !member {
				continue
			}
		}
		if restrict && !eligible[item.ID] && !membershipEligible(item, q) {
			continue
		}
		if item.AliasOf != "" || q.Project != "" && item.Project != q.Project || q.WorkType != "" && item.Type != q.WorkType {
			continue
		}
		candidates = append(candidates, item)
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].UpdatedAt.Equal(candidates[j].UpdatedAt) {
			return candidates[i].ID < candidates[j].ID
		}
		return candidates[i].UpdatedAt.After(candidates[j].UpdatedAt)
	})
	if q.Sort == "cost" {
		if candidates, err = v.sortByCost(q, candidates); err != nil {
			return out, err
		}
	}
	out.Total = len(candidates)
	costs, err := v.taskCosts()
	if err != nil {
		return out, numericError(err)
	}
	limit := q.Limit
	if limit == 0 {
		limit = 100
	}
	start := min(q.Offset, out.Total)
	end := min(start+limit, out.Total)
	candidates = candidates[start:end]
	for _, item := range candidates {
		filter := q
		filter.WorkItemID = item.ID
		filter.GroupBy = ""
		summary, err := v.summary(filter)
		if err != nil {
			return out, numericError(err)
		}

		whole, err := v.summary(Query{WorkItemID: item.ID, GroupBy: "activity"})
		if err != nil {
			return out, err
		}
		entry := ItemSummary{WholeItemTotals: whole.Coding, WorkItem: item, Totals: summary.Coding, Analysis: summary.Analysis, Providers: []string{}}
		if entry.Effort, err = effortOf(whole); err != nil {
			return out, err
		}
		entry.Baseline = baselineFor(item, costs)
		where, args, e := v.where(filter)
		if e != nil {
			return out, e
		}
		var providers, last sql.NullString
		if e = v.db.QueryRow("SELECT COUNT(DISTINCT provider||':'||session),GROUP_CONCAT(DISTINCT provider),MAX(source_time) FROM finops_units"+where, args...).Scan(&entry.Sessions, &providers, &last); e != nil {
			return out, e
		}
		if providers.Valid {
			entry.Providers = strings.Split(providers.String, ",")
			sort.Strings(entry.Providers)
		}
		if last.Valid {
			at, e := time.Parse(time.RFC3339Nano, last.String)
			if e != nil {
				return out, e
			}
			entry.LastActivity = &at
		}
		// Whole-work contribution metadata includes legacy measurements as well
		// as durable canonical memberships with no measurements.
		sessions, providerSet := map[string]bool{}, map[string]bool{}
		// Aggregated days still name their provider but no longer a session.
		contributions, e := v.db.Query("SELECT DISTINCT CASE WHEN aggregated=1 THEN NULL ELSE COALESCE(NULLIF(json_extract(data,'$.session_ref'),''),provider||':'||project||':'||session) END,provider FROM finops_units WHERE item=?", item.ID)
		if e != nil {
			return out, e
		}
		for contributions.Next() {
			var scope sql.NullString
			var provider string
			if e = contributions.Scan(&scope, &provider); e != nil {
				contributions.Close()
				return out, e
			}
			if scope.Valid {
				sessions[scope.String] = true
			}
			providerSet[provider] = true
		}
		e = contributions.Err()
		contributions.Close()
		if e != nil {
			return out, e
		}
		for ref, membership := range item.Memberships {
			sessions[ref], providerSet[membership.Provider] = true, true
		}
		entry.Sessions = len(sessions)
		entry.Providers = []string{}
		for provider := range providerSet {
			entry.Providers = append(entry.Providers, provider)
		}
		sort.Strings(entry.Providers)
		if entry.LastActivity == nil {
			at := item.UpdatedAt
			if q.SessionRef != "" {
				at = item.Memberships[q.SessionRef].UpdatedAt
			}
			entry.LastActivity = &at
		}
		out.Items = append(out.Items, entry)
	}

	return out, nil
}
func (s *Store) Receipt(q Query) (Receipt, error) {
	if q.WorkItemID == "unassigned" && q.Purpose == "" {
		q.Purpose = "coding"
	}
	v, err := s.projection(q)
	if err != nil {
		return Receipt{}, err
	}
	defer v.close()
	out := Receipt{Version: Version, Epoch: v.meta.Head.Control.Epoch, Revision: v.meta.Head.Control.Revision, Sequence: v.meta.Head.Sequence, Units: []ReceiptUnit{}, Suggestions: []SuggestionResult{}, Corrections: []CorrectionSummary{}}
	if q.WorkItemID != "" && q.WorkItemID != "unassigned" {
		item, ok := v.meta.Items[q.WorkItemID]
		if !ok {
			return out, ErrInvalid
		}
		for n := 0; item.AliasOf != "" && n < 20; n++ {
			item = v.meta.Items[item.AliasOf]
		}
		if q.SessionRef != "" {
			if _, ok := item.Memberships[q.SessionRef]; !ok {
				return out, ErrInvalid
			}
		}
		out.Item = &item
		q.WorkItemID = item.ID
	}
	out.Summary, err = v.summary(q)
	if err != nil {
		return out, numericError(err)
	}
	where, args, err := v.where(q)
	if err != nil {
		return out, numericError(err)
	}
	// Receipt units are raw detail; aggregated days count in out.Summary only.
	where += " AND aggregated=0"
	if err = v.db.QueryRow("SELECT COUNT(*) FROM finops_units"+where, args...).Scan(&out.Total); err != nil {
		return out, numericError(err)
	}
	limit := q.Limit
	if limit == 0 {
		limit = 100
	}
	args = append(args, limit, q.Offset)
	rows, err := v.db.Query("SELECT data FROM finops_units"+where+" ORDER BY source_time DESC,id LIMIT ? OFFSET ?", args...)
	if err != nil {
		return out, numericError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var b []byte
		var u ReceiptUnit
		if err = rows.Scan(&b); err != nil {
			return out, numericError(err)
		}
		if err = json.Unmarshal(b, &u); err != nil {
			return out, numericError(err)
		}
		out.Units = append(out.Units, u)
	}
	for _, suggestion := range v.meta.Suggestions {
		id := suggestion.WorkItemID
		if id == "" {
			id = "suggested-" + digest([]byte(suggestion.JobID))[:24]
		}
		for n := 0; n < 20; n++ {
			item, ok := v.meta.Items[id]
			if !ok || item.AliasOf == "" {
				break
			}
			id = item.AliasOf
		}
		if q.SessionRef != "" {
			if _, member := v.meta.Items[id].Memberships[q.SessionRef]; !member {
				continue
			}
		}
		if q.Project != "" && v.meta.Items[id].Project != q.Project {
			continue
		}
		if out.Item != nil && out.Item.ID != id {
			continue
		}
		out.Suggestions = append(out.Suggestions, suggestion)
	}
	sort.Slice(out.Suggestions, func(i, j int) bool { return out.Suggestions[i].JobID < out.Suggestions[j].JobID })
	if len(out.Suggestions) > 100 {
		out.Suggestions = out.Suggestions[:100]
	}
	key := q.WorkItemID
	if key == "" {
		key = "*"
	}
	for _, c := range v.meta.Corrections[key] {
		if q.SessionRef != "" {
			match := false
			for _, scoped := range v.meta.Corrections[q.SessionRef] {
				if scoped.OperationID == c.OperationID {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}
		out.Corrections = append(out.Corrections, c)
	}
	out.CorrectionsTotal = len(out.Corrections)
	if len(out.Corrections) > 100 {
		out.Corrections = out.Corrections[:100]
	}
	return out, numericError(rows.Err())
}

// sortByCost orders work by estimated cost, then tokens, most first, so the
// most expensive work leads every page, and drops work with no usage in the
// queried range. Usage is any unit but OpenBox's own analysis calls:
// uncertain and unpriced units count, though only additive coding units feed
// the cost key, and work whose only units are the classifier's calls on it
// is not listed. One grouped scan prices every item.
func (v *view) sortByCost(q Query, items []WorkItem) ([]WorkItem, error) {
	q.WorkItemID, q.GroupBy = "", ""
	where, args, err := v.where(q)
	if err != nil {
		return nil, numericError(err)
	}
	const costed = "accounting NOT IN ('uncertain','session_aggregate') AND purpose<>'openbox_analysis'"
	rows, err := v.db.Query("SELECT item,COALESCE(SUM(CASE WHEN "+costed+" THEN estimated END),0),COALESCE(SUM(CASE WHEN "+costed+" THEN total END),0),COALESCE(SUM(CASE WHEN purpose<>'openbox_analysis' THEN units END),0) FROM finops_units"+where+" GROUP BY item", args...)
	if err != nil {
		return nil, numericError(err)
	}
	defer rows.Close()
	type key struct{ nanos, tokens int64 }
	keys := map[string]key{}
	for rows.Next() {
		var id string
		var k key
		var used int64
		if err = rows.Scan(&id, &k.nanos, &k.tokens, &used); err != nil {
			return nil, numericError(err)
		}
		if used > 0 {
			keys[id] = k
		}
	}
	if err = rows.Err(); err != nil {
		return nil, numericError(err)
	}
	used := items[:0]
	for _, item := range items {
		if _, ok := keys[item.ID]; ok {
			used = append(used, item)
		}
	}
	sort.SliceStable(used, func(i, j int) bool {
		a, b := keys[used[i].ID], keys[used[j].ID]
		if a.nanos != b.nanos {
			return a.nanos > b.nanos
		}
		return a.tokens > b.tokens
	})
	return used, nil
}
