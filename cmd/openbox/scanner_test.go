package main

import "testing"

// The scanner's GC settings apply only where the environment sets nothing.
func TestScannerGCLeavesEnvironmentSettings(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		env                    map[string]string
		wantLimit, wantPercent int64
	}{
		{"defaults", nil, scannerMemoryLimit, scannerGCPercent},
		{"GOMEMLIMIT set", map[string]string{"GOMEMLIMIT": "1GiB"}, -1, scannerGCPercent},
		{"GOGC set", map[string]string{"GOGC": "100"}, scannerMemoryLimit, -1},
		{"both set", map[string]string{"GOMEMLIMIT": "1GiB", "GOGC": "off"}, -1, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var setLimit, setPercent int64 = -1, -1
			limit, percent := scannerGC(func(k string) string { return tc.env[k] },
				func(v int64) int64 { setLimit = v; return 0 },
				func(v int) int { setPercent = int64(v); return 0 })
			if setLimit != tc.wantLimit || limit != tc.wantLimit {
				t.Errorf("memory limit set %d, reported %d, want %d", setLimit, limit, tc.wantLimit)
			}
			if setPercent != tc.wantPercent || int64(percent) != tc.wantPercent {
				t.Errorf("GC percent set %d, reported %d, want %d", setPercent, percent, tc.wantPercent)
			}
		})
	}
}
