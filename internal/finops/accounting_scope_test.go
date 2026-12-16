package finops

import "testing"

func TestCodingWindowIgnoresAnalysisAndExcludedCalls(t *testing.T) {
	for _, tc := range []struct {
		name, purpose, overlap, granularity string
		want                                string
	}{
		{"analysis", "openbox_analysis", "", "call", "additive"},
		{"excluded coding", "coding", "hook_model_overlap_unresolved", "call", "additive"},
		{"synthetic", "coding", "synthetic_observation", "observation", "additive"},
		{"coding detail", "coding", "", "call", "uncertain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newState()
			window := observation(1, "window")
			window.Granularity, window.TurnID, window.WindowID = "window", "turn", "0:100"
			call := observation(1, "call")
			call.Purpose, call.Overlap, call.Granularity, call.TurnID = tc.purpose, tc.overlap, tc.granularity, "turn"
			st.Observations[window.ID], st.Observations[call.ID] = window, call
			for _, unit := range canonicalUnits(st) {
				if unit.ID == window.ID && unit.Accounting != tc.want {
					t.Fatalf("coding window accounting = %s; want %s", unit.Accounting, tc.want)
				}
			}
		})
	}
}
