//go:build !darwin && !windows

package main

import "github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"

// platformSealGenerations is none on a system with no protected store: the
// generations stay in the OpenBox home (weakening's fallback), where an
// agent that can write the home rolls them back with a settings file.
func platformSealGenerations() weakening.Store { return nil }
