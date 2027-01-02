package main

import (
	"errors"
	"fmt"
	"io/fs"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// The relay is the one opt-in lane: it changes a machine-wide setting (the
// system proxy) and trusts a local certificate, so it is installed only after
// the developer agreed, once per machine, through `openbox relay enable` (the
// desktop app asks during onboarding). Hooks and telemetry are set up for
// every provider regardless.
const (
	relayGranted  = "granted"
	relayDeclined = "declined"
	relayNotAsked = "not_asked"
)

// relayConsentFile is the developer's answer, in the OpenBox home.
const relayConsentFile = "relay-consent.json"

// readRelayConsent is the developer's recorded answer, for the account whose
// home is home. A machine with no answer that already has the relay's system
// proxy record was set up before the question existed, and counts as granted
// until the developer turns the relay off.
func readRelayConsent(home string) string {
	consent, err := readConsent(relayConsentFile, relayGranted, relayDeclined)
	if consent != "" {
		return consent
	}
	if errors.Is(err, fs.ErrNotExist) && home != "" {
		if entry, lerr := activation.LoadSystemEntry(home); lerr == nil && entry != nil {
			return relayGranted
		}
	}
	return relayNotAsked
}

func writeRelayConsent(consent string) error {
	return writeConsent(relayConsentFile, consent)
}

// relayStatus is the relay's state as `openbox status` reports it.
type relayStatus struct {
	// Consent is granted, declined or not_asked.
	Consent string `json:"consent"`
	// Available is whether this OS has a system proxy the relay can be reached by.
	Available bool  `json:"available"`
	VPNActive *bool `json:"vpn_active,omitempty"`
	// Active requires a committed route, trusted CA and matching live PAC script.
	Active bool `json:"active"`
	// Providers are the tools the relay serves.
	Providers []string `json:"providers"`
	// Seen are the tools whose model calls the relay has actually recorded
	// since the system proxy was pointed at it: a tool listed in Providers
	// but not here does not follow the system proxy (yet), and keeps hooks
	// and telemetry.
	Seen        []string `json:"seen"`
	Pending     bool     `json:"pending,omitempty"`
	Problem     string   `json:"problem,omitempty"`
	LastSource  string   `json:"last_source,omitempty"`
	LastCapture string   `json:"last_capture,omitempty"`
	activatedAt string
}

func currentRelayStatus(home string) relayStatus {
	st := relayStatus{Consent: readRelayConsent(home), Available: systemPACSupportedFn(), Providers: []string{}, Seen: []string{}}
	if st.Available {
		st.VPNActive = relayVPNState()
	}
	entry, err := activation.LoadSystemEntry(home)
	if err != nil {
		st.Problem = "Cannot read the relay setup record."
		return st
	}
	if entry != nil {
		st.Providers = append(st.Providers, entry.Providers...)
		st.Pending = entry.AdminPlan != ""
		st.activatedAt = entry.ActivatedAt
	}
	if st.Available && st.Consent != relayGranted && !st.Pending && legacyRelayFilesPresent(home) {
		st.Problem = "Legacy Relay files remain. Run openbox relay disable to verify trust and finish cleanup."
		return st
	}
	if st.Consent == relayGranted && st.VPNActive != nil && *st.VPNActive {
		st.Problem = relayVPNProblem
		return st
	}
	if st.Consent == relayGranted && !st.Pending {
		if entry == nil {
			st.Problem = "Setup did not finish. Connect Claude Code or Codex in Protection, then repair the relay."
		} else {
			st.Problem = relayProblem(entry)
		}
		st.Active = st.Problem == ""
	}
	return st
}

func (a *app) runRelay(args []string) int {
	usage := func() int {
		fmt.Fprintln(a.stderr, "usage: openbox relay enable|disable [--json]")
		fmt.Fprintln(a.stderr, "       openbox relay          (shows whether the relay is on)")
		fmt.Fprintln(a.stderr, "The relay is an optional extra lane: it points this Mac's system proxy at a local relay")
		fmt.Fprintln(a.stderr, "and trusts its certificate, so model calls from apps and browsers that follow the system")
		fmt.Fprintln(a.stderr, "proxy are recorded too. Hooks and telemetry work without it.")
		return exitUsage
	}
	if len(args) == 0 {
		st := currentRelayStatus(a.homeDir())
		fmt.Fprintf(a.stdout, "relay: consent %s, active %v, serves %v\n", st.Consent, st.Active, st.Providers)
		if st.Problem != "" {
			fmt.Fprintln(a.stdout, st.Problem)
		} else if st.Pending {
			fmt.Fprintln(a.stdout, "Waiting for administrator approval.")
		}
		if notice := managedRelayRenewal(); a.managedRelay && notice != "" {
			fmt.Fprintln(a.stdout, notice)
		}
		return exitOK
	}
	if len(args) > 1 {
		return usage()
	}
	switch args[0] {
	case "enable":
		return a.relayEnable()
	case "disable":
		return a.relayDisable()
	}
	return usage()
}

// relayEnable records consent and sets the relay up for the installed tools:
// the same lane install `init` runs, so the relay unit, the telemetry restart
// and the system proxy happen in the order that records each call once.
func (a *app) relayEnable() int {
	if code, stop := a.refuseInAgentSession("openbox relay enable"); stop {
		return code
	}
	a.setResult("follow_up", []map[string]any{})
	defer func() { a.setResult("pending_admin", a.adminPending) }()
	if !systemPACSupportedFn() {
		return a.errorf("the relay is reached through the system proxy, which OpenBox can set on macOS only; " +
			"hooks and telemetry keep recording here")
	}
	if problem := relayEnableProblem(); problem != "" {
		return a.errorf("%s", problem)
	}
	if err := writeRelayConsent(relayGranted); err != nil {
		return a.errorf("recording your answer: %v", err)
	}
	a.row("relay", "turned on by you")
	home := a.homeDir()
	var tool provider.Name
	for _, p := range relayProviders {
		if providerInstalledFn(home, p) {
			tool = p
			break
		}
	}
	if tool == "" {
		a.row("", "no coding agent is protected yet; the relay is set up with the first one")
		return exitOK
	}
	if !a.managedRelay {
		if err := a.reissueLegacyCAIfNeeded(); err != nil {
			fmt.Fprintf(a.stderr, "warning: could not re-issue the legacy CA: %v\n", err)
		}
	}
	report := a.setupLanes(laneRequest{
		telemetry:     true,
		transport:     true,
		telemetryAddr: telemetry.DefaultAddr,
		transportAddr: transport.DefaultAddr,
		provider:      string(tool),
	})
	report.local = toolStandalone(string(tool))
	report.print(a)
	if len(report.failed) > 0 {
		return a.errorf("the relay did not come up for: %v; see the warnings above", report.failed)
	}
	return exitOK
}

// relayDisable records the refusal, restores the system proxy and removes the
// certificate's trust, and only then stops the relay: stopping it first would
// leave the system proxy pointing at nothing while the restore waits for an
// administrator. Run again once that step is done; it then stops the relay.
func (a *app) relayDisable() int {
	if code, stop := a.refuseInAgentSession("openbox relay disable"); stop {
		return code
	}
	a.setResult("follow_up", []map[string]any{})
	defer func() { a.setResult("pending_admin", a.adminPending) }()
	if err := writeRelayConsent(relayDeclined); err != nil {
		return a.errorf("recording your answer: %v", err)
	}
	a.row("relay", "turned off by you; hooks and telemetry keep recording")
	home := a.homeDir()
	if a.deactivateSystemPAC(home) {
		if a.managedRelay && !a.adminPending {
			return a.errorf("%s", a.relayCleanupMessage("openbox relay disable"))
		}
		a.row("", "the relay keeps running until the system proxy is restored; run `openbox relay disable` "+
			"again after the administrator step")
		return exitOK
	}
	if a.managedRelay {
		if err := a.reportDeactivation("transport", home, claudeSettingsPath(home), activation.LaneTransport, false); err != nil {
			return a.errorf("Relay environment cleanup pending. Retry openbox relay disable: %v", err)
		}
		return exitOK
	}
	if !transportInstalled(home) {
		return exitOK
	}
	if res := a.runRemovals(home, removalRequest{transport: true}); !res.ok() {
		return exitError
	}
	a.row("removed", "the relay")
	return exitOK
}
