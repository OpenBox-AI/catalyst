//go:build rune_desktop && !rune_official

package sysinfo

// Services started from the Rune package answer to that app, under the same
// checks as the Catalyst app.
func init() { winDesktop = "catalyst rune dev.exe" }
