//go:build !race

package secrets

// raceEnabled reports a -race build. The race detector instruments
// allocations, so allocation counts measured under it are not stable.
const raceEnabled = false
