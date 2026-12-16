//go:build race

package atr

// regexp2TimeoutScale stretches Regexp2MatchTimeout in a build with the race
// detector. MatchTimeout bounds the work of one window's call by the wall
// clock, and the race detector runs the same regexp2 work about 25 times
// slower (measured over every bundled regexp2 pattern), so the unscaled
// bound would read instrumentation as backtracking. Ten keeps a window's
// cost well inside the bound on a loaded machine while a pattern that does
// backtrack still stops within a second.
const regexp2TimeoutScale = 10
