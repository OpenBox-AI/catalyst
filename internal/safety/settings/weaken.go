package settings

import (
	"fmt"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
)

// Weakens lists, one line each, how after protects less than before: safety
// turned off, a lower preset, a check or a single detector at a lower mode.
// Empty when after is as strict or stricter everywhere. A change that only
// tightens needs no confirmation; one that loosens anything does.
func Weakens(before, after Settings) []string {
	var out []string
	if before.Enabled && !after.Enabled {
		return []string{"safety: on to off"}
	}
	if presetRank[after.Preset] < presetRank[before.Preset] {
		out = append(out, fmt.Sprintf("preset: %s to %s", before.Preset, after.Preset))
	}
	if !after.Enabled {
		return out
	}
	cat, err := builtin.Catalogue()
	if err != nil {
		// The catalogue is embedded; without it nothing can be compared, so
		// the change is treated as loosening.
		return append(out, "the safety catalogue could not be read")
	}
	for _, ch := range cat.Checks {
		if b, a := before.Mode(ch.ID), after.Mode(ch.ID); modeRank[a] < modeRank[b] {
			out = append(out, fmt.Sprintf("%s: %s to %s", ch.ID, b, a))
		}
	}
	return out
}
