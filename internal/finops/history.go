package finops

import (
	"sort"
)

func correctionHistory(st state) map[string][]CorrectionSummary {
	out := map[string][]CorrectionSummary{}
	for _, c := range st.Corrections {
		entry := CorrectionSummary{OperationID: c.ID, Action: c.Action, At: c.At, Undoable: patchEqual(beforePatch(st, c.After), c.After)}
		out["*"] = append(out["*"], entry)
		ids := map[string]bool{}
		for id := range c.Before.Items {
			ids[id] = true
		}
		for id := range c.After.Items {
			ids[id] = true
		}
		for _, a := range c.Before.Allocations {
			if a != nil && a.WorkItemID != "" {
				ids[a.WorkItemID] = true
			}
		}
		for _, a := range c.After.Allocations {
			if a != nil && a.WorkItemID != "" {
				ids[a.WorkItemID] = true
			}
		}
		refs := map[string]bool{}
		for _, p := range []patch{c.Before, c.After} {
			for _, item := range p.Items {
				if item != nil {
					for ref := range item.Memberships {
						refs[ref] = true
					}
				}
			}
			for _, a := range p.Allocations {
				if a != nil {
					if ref := st.Observations[a.ObservationID].SessionRef; ref != "" {
						refs[ref] = true
					}
				}
			}
		}
		for ref := range refs {
			out[ref] = append(out[ref], entry)
		}
		for id := range ids {
			out[id] = append(out[id], entry)
		}
	}
	for id := range out {
		sort.Slice(out[id], func(i, j int) bool {
			a, b := out[id][i], out[id][j]
			if a.At.Equal(b.At) {
				return a.OperationID > b.OperationID
			}
			return a.At.After(b.At)
		})
	}
	return out
}
