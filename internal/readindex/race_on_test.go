//go:build race

package readindex

// raceEnabled reports a -race build. The race detector instruments the
// pure-Go zstd decoder, so a read that fits its production deadline in a
// normal build can overrun it under the detector.
const raceEnabled = true
