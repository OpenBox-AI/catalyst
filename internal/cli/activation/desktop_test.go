package activation

import "testing"

// A desktop app outside the relay, or one whose coverage cannot be
// established, is a gap doctor reports as information, never as passing.
func TestDesktopCoverageGap(t *testing.T) {
	for _, tc := range []struct {
		name string
		d    DesktopCoverage
		gap  bool
	}{
		{"routed", DesktopCoverage{Supported: true, Running: true, ThroughRelay: true}, false},
		{"not running", DesktopCoverage{Supported: true}, false},
		{"direct to provider", DesktopCoverage{Supported: true, Running: true, DirectToProvider: true}, true},
		{"relay beside a provider address", DesktopCoverage{Supported: true, Running: true, ThroughRelay: true, DirectToProvider: true}, false},
		{"presence unknown", DesktopCoverage{Supported: true, PresenceUnknown: true}, true},
		{"unsupported platform", DesktopCoverage{}, true},
	} {
		if got := tc.d.Gap(); got != tc.gap {
			t.Errorf("%s: Gap() = %v, want %v", tc.name, got, tc.gap)
		}
	}
}
