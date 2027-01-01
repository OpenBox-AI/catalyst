//go:build rune_desktop && !rune_official

package main

import "runtime"

// The CLI in the Rune package serves that app. The folder holds the app's own
// state, and backup recovery and removal refuse any other. Both names are the
// app's: preferences.rs and package.py keep them, and a test compares them.
func init() {
	desktopIdentifier = "ai.openbox.catalyst.rune"
	desktopProcess = "catalyst-rune"
	if runtime.GOOS == "windows" {
		desktopProcess = "Catalyst Rune Dev"
	}
}
