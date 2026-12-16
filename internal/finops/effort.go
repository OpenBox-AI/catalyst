package finops

import (
	"slices"
)

// unlabelled is the effort group of usage with no single activity.
const unlabelled = "unlabelled"

// effortOf splits a whole-task summary grouped by activity.
func effortOf(whole Summary) (*Effort, error) {
	if whole.Coding.Units == 0 {
		return nil, nil
	}
	e := &Effort{ByActivity: []Group{}, Partial: whole.Coding.UnpricedUnits > 0}
	byKey := map[string]Totals{}
	var rework int64
	for _, g := range whole.Groups {
		key := g.Key
		switch key {
		case "unknown", "mixed", AggregatedGroup, "":
			key = unlabelled
		}
		t := byKey[key]
		if err := mergeTotals(&t, g.Totals); err != nil {
			return nil, err
		}
		byKey[key] = t
		if key == unlabelled {
			e.UnlabelledUSDNanos += g.Totals.EstimatedUSDNanos
		} else {
			e.LabelledUSDNanos += g.Totals.EstimatedUSDNanos
		}
		if key == "rework" {
			rework += g.Totals.EstimatedUSDNanos
		}
	}
	for key, t := range byKey {
		e.ByActivity = append(e.ByActivity, Group{Key: key, Totals: t})
	}
	slices.SortFunc(e.ByActivity, func(a, b Group) int { return activityOrder(a.Key) - activityOrder(b.Key) })
	if e.LabelledUSDNanos > 0 {
		e.ReworkShareBP = Ptr(basisPoints(rework, e.LabelledUSDNanos))
	}
	if priced := e.LabelledUSDNanos + e.UnlabelledUSDNanos; priced > 0 {
		e.UnlabelledShareBP = Ptr(basisPoints(e.UnlabelledUSDNanos, priced))
	}
	return e, nil
}

// activityOrder is the order the work usually happens in, unlabelled last.
func activityOrder(key string) int {
	if i := slices.Index([]string{"investigate", "implement", "test", "document", "review", "rework"}, key); i >= 0 {
		return i
	}
	return 99
}

// basisPoints is part/whole in hundredths of a percent, rounded down. Both
// are at most MaxSafeInteger, so the product fits in 64 bits only after
// scaling the whole down when needed.
func basisPoints(part, whole int64) int64 {
	for part > (1<<63-1)/10000 {
		part, whole = part/2, whole/2
	}
	if whole == 0 {
		return 0
	}
	return part * 10000 / whole
}

// taskCost is one task's counted coding cost.
type taskCost struct {
	project, workType string
	nanos             int64
}

// taskCosts is the counted coding cost of every task with a cost above zero,
// keyed by the task usage now counts under.
func (v *view) taskCosts() (map[string]taskCost, error) {
	rows, err := v.db.Query("SELECT item,SUM(estimated) FROM finops_units WHERE item<>'' AND purpose<>'openbox_analysis' AND accounting NOT IN ('uncertain','session_aggregate') GROUP BY item HAVING SUM(estimated)>0")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]taskCost{}
	for rows.Next() {
		var id string
		var nanos int64
		if err = rows.Scan(&id, &nanos); err != nil {
			return nil, err
		}
		if item, ok := v.meta.Items[id]; ok && item.AliasOf == "" {
			out[id] = taskCost{project: item.Project, workType: item.Type, nanos: nanos}
		}
	}
	return out, rows.Err()
}

// baselineFor compares a task with the other tasks of its type in its project.
func baselineFor(item WorkItem, costs map[string]taskCost) *Baseline {
	if item.Type == "unknown" || item.Type == "" {
		return nil
	}
	var others []int64
	for id, c := range costs {
		if id != item.ID && c.project == item.Project && c.workType == item.Type {
			others = append(others, c.nanos)
		}
	}
	if len(others) < MinBaselineTasks {
		return nil
	}
	slices.Sort(others)
	mid := len(others) / 2
	median := others[mid]
	if len(others)%2 == 0 {
		median = others[mid-1] + (others[mid]-others[mid-1])/2
	}
	return &Baseline{WorkType: item.Type, MedianUSDNanos: median, Tasks: len(others)}
}
