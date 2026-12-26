package main

import (
	"os"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// systemPACSupportedFn is whether this OS has a system PAC activation at all.
// A seam so a test can stand a macOS machine up on any host, and a Linux or
// Windows one on macOS.
var systemPACSupportedFn = activation.SystemPACSupported

// relayConsentedFn is whether the developer agreed to the relay on this
// machine (`openbox relay enable`, or the desktop app's onboarding question).
// The one place that answer is read; a seam for tests.
var relayConsentedFn = func() bool {
	home, _ := os.UserHomeDir()
	return readRelayConsent(home) == relayGranted
}

// relayProviders is every provider the relay can serve, in the stable order
// the unit and the PAC render them.
var relayProviders = []provider.Name{provider.ClaudeCode, provider.Codex, provider.Muse}

// providerInstalledFn reports whether OpenBox has set anything up for p on
// this machine. A seam for tests.
var providerInstalledFn = func(home string, p provider.Name) bool {
	switch p {
	case provider.ClaudeCode:
		return hooksInstalled(string(provider.ClaudeCode))
	case provider.Codex:
		return codexInstalled()
	case provider.Muse:
		return hooksInstalled(string(provider.Muse)) || providers.HasOwnedMuseTelemetry(providers.MuseSettingsPath(), home)
	}
	return false
}

// derivedTransportProviders is the set of installed providers whose model
// calls can reach the transport relay on this machine. One answer feeds both
// halves of an install, so they cannot drift: it is written into the relay's
// unit as --providers (what the relay intercepts and serves in its PAC) and
// into the system-PAC activation record (what the election reads).
//
// The relay is reached only through the system PAC, never through a tool's
// own settings or environment, so the set is empty wherever there is no
// system PAC, and otherwise every installed provider: a surface of that tool
// which honours the PAC gets the relay as an extra lane, and one that does not
// keeps hooks and telemetry.
//
// installing is the provider the running `init` is for, which counts as
// installed before anything it writes exists. Order is stable so a repeated
// install renders the same unit.
func derivedTransportProviders(home string, installing provider.Name) []string {
	set := []string{}
	if !systemPACSupportedFn() {
		return set
	}
	for _, p := range relayProviders {
		if installing == p || providerInstalledFn(home, p) {
			set = append(set, string(p))
		}
	}
	return set
}

// codexInstalled reports whether OpenBox has installed anything for Codex on
// this machine: its owned [otel] block or its hook registration.
func codexInstalled() bool {
	if providers.HasOwnedCodexOtel(providers.CodexConfigTOMLPath()) {
		return true
	}
	return hooksInstalled(string(provider.Codex))
}

// hasProvider reports whether set names p.
func hasProvider(set []string, p provider.Name) bool {
	for _, s := range set {
		if s == string(p) {
			return true
		}
	}
	return false
}

// A previous grant can predate the first provider install. Defer just
// the relay while a VPN is active, keeping hooks and telemetry available.
func (a *app) installTransportArm(p provider.Name) bool {
	if !hasTransportArm(p) {
		return false
	}
	if problem := relayEnableProblem(); problem != "" {
		a.row("relay", "setup skipped. %s", problem)
		return false
	}
	return true
}

// hasTransportArm reports whether `init` for p installs the relay: any
// provider the relay serves, where a system PAC can route to it and the
// developer agreed to the relay.
func hasTransportArm(p provider.Name) bool {
	for _, served := range relayProviders {
		if p == served {
			return systemPACSupportedFn() && relayConsentedFn()
		}
	}
	return false
}
