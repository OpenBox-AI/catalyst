package main

import (
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	// Register the lasting choices and their consent descriptions in the approval service.
	_ "github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// installSealGenerations makes this process keep the settings seal
// generations in its system's protected store (the Keychain on macOS, the
// approval service on Windows). With none, weakening's fallback, a file in
// the OpenBox home, is used.
func installSealGenerations() {
	if s := platformSealGenerations(); s != nil {
		weakening.SetStore(s)
		devconfig.RequireEnrollment = true
	}
}
