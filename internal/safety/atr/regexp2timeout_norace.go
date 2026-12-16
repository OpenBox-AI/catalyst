//go:build !race

package atr

// regexp2TimeoutScale leaves Regexp2MatchTimeout at 50ms in an ordinary
// build (see the race build's definition).
const regexp2TimeoutScale = 1
