package lms

import (
	"testing"
	"time"
)

// The same warning that prevents a second allocation should leave a warm
// stream available when the full steady-state memory budget is present.
func TestJevDarwinPressureBudget(t *testing.T) {
	const gib = 1 << 30
	for _, tc := range []struct {
		name             string
		pressure         uint32
		available        uint64
		retain, allocate bool
	}{
		{"normal", 1, 7 * gib, true, true},
		{"warning", 2, 7 * gib, true, false},
		{"at floor", 2, 4 * gib, true, false},
		{"warning below floor", 2, 4*gib - 1, false, false},
		{"critical", 4, 9 * gib, false, false},
		{"unknown", 0, 8 * gib, false, false},
		{"unexpected", 3, 8 * gib, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			budget := func(resident bool) func() (uint64, uint64) {
				return func() (uint64, uint64) { return jevDarwinBudget(tc.pressure, 36*gib, tc.available, resident) }
			}
			g := jevGPU{memory: budget(false), residentMemory: budget(true), overflowSafe: func() bool { return true }, now: time.Now, cancel: func() {}}
			if g.canRetain() != tc.retain || g.canOverflow(false) != tc.allocate || g.canOverflow(true) != tc.allocate || jevGPUHeadroom(g.memory()) != tc.allocate {
				t.Fatal("incorrect steady-state or allocation budget")
			}
			g.ready = make(chan *jevNativeSession)
			if g.canRetain() != tc.allocate {
				t.Fatal("applied resident exemption to warm-up")
			}
		})
	}
}
