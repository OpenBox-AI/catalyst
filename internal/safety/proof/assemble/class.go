// Package assemble constructs value-free findings for a single proposed call.
package assemble

import "github.com/openbox-ai/openbox-shift-left/internal/safety/proof"

func classFor(id string, confirmable bool) string {
	if id == "" {
		return "severity"
	}
	if !confirmable {
		for _, r := range proof.Builtin().Rows {
			if r.ID != id {
				continue
			}
			for _, cells := range r.Cells {
				for _, c := range cells {
					if c.Floor == proof.Confirm {
						return id + "-no-confirm"
					}
				}
			}
		}
	}
	return id
}
