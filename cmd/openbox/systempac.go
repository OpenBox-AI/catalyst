package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// This file is the WIRING half of the system PAC/CA-trust activation
// (macOS): the library
// itself (internal/cli/activation) never decides WHEN to run, only HOW. Every
// call into it goes through the four seams below, so a test can make the
// whole step a no-op (fakeSupervisor, newLaneHarness) or drive it against a
// scripted argv recorder without ever shelling out to sudo, networksetup or
// security.
var (
	activateSystemPACFn   = activation.ActivateSystemPAC
	deactivateSystemPACFn = activation.DeactivateSystemPAC
	liveSystemPACFn       = activation.LiveSystemPAC
	// systemPACRunner is the Runner every one of the three functions above is
	// handed. Production is activation.ExecRunner; a test overrides this
	// instead of (or as well as) the three function seams when it wants the
	// REAL darwin arm exercised against a fake argv recorder.
	systemPACRunner activation.Runner = activation.ExecRunner
)

// systemPACURL is the relay's own PAC endpoint. Never "localhost": some
// clients resolve that name differently than the loopback IP the relay
// actually listens on (matches the library's own Plan.PACURL doc).
func systemPACURL(addr string) string { return "http://" + addr + "/proxy.pac" }

// runSystemPACActivation is the last step of an install with a relay, called
// by setupLanes strictly AFTER the relay's unit was proven listening and the
// telemetry unit was restarted onto this binary -- so a failure here never
// rolls back a working unit: the PAC write is the routing step layered onto
// an already-running relay, not a precondition for it. It is never reached
// when the relay did not come up.
//
// providers is the derived set (derivedTransportProviders), recorded verbatim
// as the activation record's Providers: Codex's election reads it.
func (a *app) runSystemPACActivation(homeDir, addr, caPath string, providers []string) activation.Outcome {
	pacURL := systemPACURL(addr)
	if a.managedRelay {
		if addr != transport.DefaultAddr {
			return activation.Outcome{Class: activation.Failed, Reason: "invalid relay address"}
		}
		caPath = managedRootPEM()
	}
	caPEM, err := os.ReadFile(caPath)
	if err != nil && !(a.managedRelay && os.IsNotExist(err)) {
		return activation.Outcome{Class: activation.Failed,
			Reason: fmt.Sprintf("reading the CA certificate at %s: %v", caPath, err)}
	}
	if entry, active := systemPACAlreadyActive(homeDir, pacURL, caPEM, providers); active && (!a.managedRelay || entry.ManagedRelay) {
		return activation.Outcome{Class: activation.Activated, Entry: entry}
	}
	outcome, err := activateSystemPACFn(context.Background(), systemPACRunner, activation.Plan{
		ManagedRelay: a.managedRelay, HomeDir: homeDir,
		PACURL:    pacURL,
		CAPath:    caPath,
		CAPEM:     caPEM,
		Providers: providers,
		// The app has no terminal to ask for sudo on: it writes the pending
		// record and an admin plan, and the administrator dialog applies it.
		DeferAdmin: a.machine,
	})
	if err != nil {
		return activation.Outcome{Class: activation.Failed, Reason: err.Error()}
	}
	if a.managedRelay && !a.machine && outcome.Class == activation.NeedsAdmin {
		if err := a.finishRelayPlan(outcome.AdminPlan); err != nil {
			return activation.Outcome{Class: activation.Failed, Reason: err.Error()}
		}
		entry, err := activation.LoadSystemEntry(homeDir)
		if err != nil || entry == nil || entry.Pending || !entry.PACActivated {
			return activation.Outcome{Class: activation.Failed, Reason: "Relay activation not confirmed"}
		}
		return activation.Outcome{Class: activation.Activated, Entry: entry}
	}
	return outcome
}

func managedRootPEM() string {
	return filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), "relay", "root.pem")
}

func (a *app) finishRelayPlan(plan activation.AdminPlanRef) error {
	result, reason := elevateAdminApply(a, plan)
	if result != elevationApplied {
		return fmt.Errorf("Relay needs administrator approval. Retry from OpenBox. %s", reason)
	}
	if a.runAdminFinalize([]string{"--plan", plan.Path}) != exitOK {
		return fmt.Errorf("Relay administrator step not confirmed")
	}
	return nil
}

// systemPACAlreadyActive is the second-invocation skip: a second `init` must
// not prompt again when nothing about this machine's activation has
// changed. The library itself always authorizes before doing anything, so
// this check lives here, in the wiring, not in internal/cli/activation. It
// returns the loaded entry (nil on any read error, alongside false) so the
// caller never has to re-load it itself. Active requires all of:
//   - a record already claiming Activated for this exact PAC URL;
//   - the recorded CA fingerprint matching the CA CURRENTLY on disk -- a
//     legacy-CA re-issue (internal/transport) changes the file's content
//     under the same path without updating this record itself, and skipping
//     this check would leave the new CA silently untrusted while this record
//     and `doctor` both keep reporting a healthy activation;
//   - the recorded provider set being exactly the one about to be activated:
//     the relay serves its PAC from its own --providers, but the election reads
//     this record, so a record missing a newly installed provider has to be
//     re-committed, not skipped;
//   - a LIVE read confirming every enabled scope still points at us;
//   - that same fingerprint still present in the System keychain's trust
//     store -- a hand-removed trust entry must not read as still active.
func systemPACAlreadyActive(homeDir, pacURL string, caPEM []byte, providers []string) (*activation.SystemEntry, bool) {
	entry, err := activation.LoadSystemEntry(homeDir)
	if err != nil || entry == nil || entry.Pending || entry.Failed || entry.Declined || entry.AdminPlan != "" || !entry.PACActivated || entry.PACURL != pacURL {
		return entry, false
	}
	if !sameProviderSet(entry.Providers, providers) {
		return entry, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return entry, verifyRelayConfiguration(ctx, entry, caPEM) == ""
}

func verifyRelayConfiguration(ctx context.Context, entry *activation.SystemEntry, caPEM []byte) string {
	currentSHA1, err := activation.SHA1Fingerprint(caPEM)
	if err != nil || entry.CATrust == nil || currentSHA1 != entry.CATrust.SHA1 {
		return "The relay certificate has changed."
	}
	live, err := liveSystemPACFn(ctx, systemPACRunner)
	if err != nil || len(live) == 0 {
		return "Cannot verify the macOS proxy settings."
	}
	for _, scope := range live {
		if !scope.Enabled || !scope.URLPresent || scope.URL != entry.PACURL {
			return "The macOS proxy is disabled or points elsewhere."
		}
	}
	present, err := activation.CATrustVerified(ctx, systemPACRunner, *entry.CATrust)
	if err != nil || !present {
		return "Cannot verify relay certificate trust."
	}
	if entry.ManagedRelay {
		if err := verifyRelayTLS(ctx, transport.DefaultAddr, caPEM, entry.Providers, true); err != nil {
			return "Cannot verify the protected Relay TLS connection."
		}
	}
	return ""
}

// retireCodexProxyArm commits Codex's removal from the system-PAC record, the
// first step of taking its proxy arm down. A record that does not list Codex
// (or no record) is left alone. A failure is reported and the removal goes on:
// the PAC and the unit still have to come down, and the relay stops being
// elected the moment it stops answering.
func (a *app) retireCodexProxyArm(home string) {
	entry, err := activation.LoadSystemEntry(home)
	if err != nil {
		fmt.Fprintf(a.stderr, "warning: could not read the system PAC record: %v\n", err)
		return
	}
	if entry == nil || !slices.Contains(entry.Providers, "codex") {
		return
	}
	if err := activation.RemoveSystemProvider(home, "codex"); err != nil {
		fmt.Fprintf(a.stderr, "warning: could not remove Codex from the system PAC record: %v\n", err)
		return
	}
	a.row("retired", "Codex's proxy arm; its model calls are the telemetry lane's again")
}

// sameProviderSet compares two provider lists as sets.
func sameProviderSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

// deactivateSystemPAC restores the system PAC and untrusts the CA before the
// caller (runRemovals) lets purgeLaneData delete the CA files
// entry.CATrust names -- the trust-before-PAC ordering, reversed for
// removal, requires it: untrusting a CA whose files are already gone can never
// work. A machine that never activated system PAC (LoadSystemEntry returns
// nil) never calls the Runner seam at all.
//
// It reports whether the system record must be KEPT: true when the proxy
// settings or the CA trust were not restored, so the record is still the
// only description of what is left on the machine. doctor reads it, and a
// second `openbox uninstall` retries from it.
func (a *app) deactivateSystemPAC(home string) (keepRecord bool) {
	a.relayCleanupErr = nil
	entry, err := activation.LoadSystemEntry(home)
	if err != nil {
		fmt.Fprintf(a.stderr, "warning: could not read the system PAC record: %v\n", err)
		a.relayCleanupErr = fmt.Errorf("Could not read the system proxy record: %w", err)
		return true
	}
	if a.managedRelay && (entry == nil || len(entry.Scopes) == 0 && (entry.CATrust == nil || entry.CATrust.SHA1 == "")) {
		entry, err = orphanRelayEntry(home)
		if err != nil {
			fmt.Fprintf(a.stderr, "Relay cleanup pending: %v\n", err)
			a.relayCleanupErr = err
			return true
		}
	}
	if entry == nil {
		return false
	}
	if a.machine {
		return a.planSystemPACDeactivation(home, entry)
	}
	if a.managedRelay {
		plan, err := activation.PlanSystemPACDeactivation(home, *entry)
		if err == nil {
			err = a.finishRelayPlan(plan.AdminPlan)
		}
		if err != nil {
			a.printSystemPACDeactivateFailed(entry, err.Error(), nil)
			return true
		}
		return false
	}
	report, runErr := deactivateSystemPACFn(context.Background(), systemPACRunner, *entry)
	switch {
	case runErr != nil:
		a.printSystemPACDeactivateFailed(entry, runErr.Error(), nil)
		return true
	case report.Class != "":
		reason := string(report.Class)
		if report.Reason != "" {
			reason += ": " + report.Reason
		}
		a.printSystemPACDeactivateFailed(entry, reason, report.Manual)
		return true
	default:
		for _, svc := range report.Restored {
			a.row("restored", "system proxy for %s", svc)
		}
		for _, svc := range report.Drift {
			a.row("drift", "%s's auto-proxy URL is not ours; left alone", svc)
		}
		if err := activation.ClearSystemEntry(home); err != nil {
			fmt.Fprintf(a.stderr, "warning: could not clear the system PAC record: %v\n", err)
		}
		return false
	}
}

// errRelayStillRouted is live routing at the Relay, as opposed to a proxy state
// that could not be read: an administrator step can clear the first.
var errRelayStillRouted = errors.New("Relay still owns active routing. Restore proxy settings before stopping it")

func relayRoutingClear(ctx context.Context) error {
	states, err := activation.LiveSystemPAC(ctx, systemPACRunner)
	if err != nil {
		return err
	}
	for _, state := range states {
		if state.Enabled && state.URL == systemPACURL(transport.DefaultAddr) {
			return errRelayStillRouted
		}
	}
	return nil
}

// relayTrustError lists every certificate and trust entry that needs a person
// to establish who owns it before Relay cleanup may continue.
type relayTrustError struct{ entries []string }

func (e *relayTrustError) Error() string { return strings.Join(e.entries, "; ") }

// relayResidue is what was checked about a Relay whose cleanup did not finish.
type relayResidue struct {
	// trust means certificate trust stopped the cleanup.
	trust bool
	// routing is nil when no proxy setting names Relay, errRelayStillRouted when
	// one does, and any other error when the settings could not be read.
	routing error
}

func (a *app) checkRelayResidue() *relayResidue {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var trust *relayTrustError
	return &relayResidue{trust: errors.As(a.relayCleanupErr, &trust), routing: relayRoutingClear(ctx)}
}

func (r relayResidue) routingText() string {
	switch {
	case r.routing == nil:
		return "The macOS system proxy does not point at Relay."
	case errors.Is(r.routing, errRelayStillRouted):
		return "The macOS system proxy is STILL ROUTED to Relay."
	default:
		return fmt.Sprintf("Proxy routing is UNKNOWN because the macOS proxy settings could not be read (%v).", r.routing)
	}
}

// relayCleanupMessage names what stopped the Relay cleanup, so the developer
// can act on it: a leftover certificate needs a different fix from a proxy.
func (a *app) relayCleanupMessage(action string) string {
	if a.relayCleanupErr == nil {
		return fmt.Sprintf("Relay cleanup pending. Retry %s.", action)
	}
	return fmt.Sprintf("Relay cleanup pending. %s. Then retry %s.", strings.TrimRight(a.relayCleanupErr.Error(), "."), action)
}

// printSystemPACDeactivateFailed is the exact-manual-commands-with-SHA-1
// report line uninstall prints when deactivation cannot finish. manual is
// the library's own command list when it has one (declined/failed at the authorize stage);
// the fallback below (built from entry's own recorded fields) covers the one
// shape the library does not populate Manual for: a hard error partway
// through deactivation, after authorization succeeded. Both shapes are
// printed here, before purgeLaneData deletes the CA files this entry names,
// but pasted by a developer AFTER that deletion has already happened -- so
// neither may print `remove-trusted-cert -d <path>`, which needs a file that
// will already be gone; `delete-certificate -Z <sha1> <keychain>` matches by
// fingerprint alone and needs no file.
func (a *app) printSystemPACDeactivateFailed(entry *activation.SystemEntry, reason string, manual []string) {
	a.adminPending = true
	if a.managedRelay {
		a.row("system PAC", "Relay cleanup pending (%s). Retry openbox relay disable and verify proxy and trust settings.", reason)
		return
	}
	a.nextRowStep = &rowStepOverride{status: "needs_admin", fields: map[string]any{"manual": manualOrFingerprint(entry, manual)}}
	a.row("system PAC", "NOT restored (%s); the OS-side proxy settings and/or CA trust are left", reason)
	a.row("", "as they are. Its CA key is deleted below regardless, so a leaked trust entry")
	a.row("", "cannot mint anything new; clear the dangling entry by hand:")
	if len(manual) > 0 {
		for _, cmd := range manual {
			a.row("", "  %s", cmd)
		}
		return
	}
	if entry.CATrust != nil {
		a.row("", "  sudo security delete-certificate -Z %s %s", entry.CATrust.SHA1, entry.CATrust.Keychain)
	}
}

// reissueLegacyCAIfNeeded is step (a): called BEFORE the transport unit is
// (re)installed, so a legacy constrained CA is replaced before anything
// trusts or serves it under the old, constrained shape. Idempotent
// (transport.ReissueIfNeeded), and reports exactly once, only when it
// actually reissued something.
func (a *app) reissueLegacyCAIfNeeded() error {
	if a.managedRelay {
		return nil
	}
	openboxHome, err := devconfig.Home()
	if err != nil {
		return err
	}
	before, err := transport.LoadOrCreateCA(openboxHome)
	if err != nil {
		return err
	}
	if !transport.CANeedsReissue(before) {
		return nil
	}
	if _, err := transport.ReissueIfNeeded(openboxHome); err != nil {
		return err
	}
	a.row("CA re-issued", "the legacy constrained CA was replaced with an unconstrained one;")
	a.row("", "restart Claude Code (and any other tool trusting it) to pick up the new certificate")
	return nil
}

// printSystemPAC is the init report's own disclosure block, called from
// laneReport.print only when the transport lane actually installed (the
// system PAC step is never attempted for a telemetry-only or Codex-only
// install). r.systemPAC.Class == "" means the step was never even reached
// (setupTransport itself failed before calling activate, or telemetry-only).
func (r laneReport) printSystemPAC(a *app) {
	if r.systemPAC.Class == "" {
		return
	}
	switch {
	case r.systemPAC.Class == activation.Activated:
		a.printSystemPACActive(r.systemPAC)
	case len(r.systemPAC.Manual) == 0:
		// The unsupported-OS arm: no manual commands exist because the shapes
		// are unmeasured on this OS, and a guessed command is worse than none.
		a.row("system PAC", "not activated (not yet supported on %s in this build); %s", runtime.GOOS, r.stays())
		a.row("", "desktop apps and browsers are not covered")
	default:
		a.printSystemPACNotActive(r.systemPAC, r.stays())
	}
}

// stays is what keeps recording this provider's model calls while the system
// PAC is not active.
func (r laneReport) stays() string {
	if r.codex {
		return "Codex's model calls stay with its telemetry lane"
	}
	if r.muse {
		return "Muse Code's model calls stay with its telemetry lane"
	}
	return "Claude Code's model calls stay with its telemetry lane"
}

// printSystemPACActive is the disclosure required whenever activation is
// ACTIVE: the install report names, item by item (which hosts, the unconstrained-CA blast radius, `; DIRECT`,
// the sudo/trust prompt).
func (a *app) printSystemPACActive(o activation.Outcome) {
	url := ""
	if o.Entry != nil {
		url = o.Entry.PACURL
	}
	a.row("system PAC", "ACTIVE; %s", url)
	a.note(
		"Apps and browsers that follow the system proxy send traffic for governed",
		"hosts through a local relay that decrypts it with an OpenBox-held key.",
		"A claude.ai chat (browser or the Claude app) is RECORDED as its own session,",
		"one per conversation, prompt and reply included under content_capture.",
		"The protected signing key is local to this Mac. Relay only issues certificates",
		"for approved hosts. Use openbox relay disable to remove its trust.",
		"`; DIRECT` in the PAC means a stopped relay lets that traffic through",
		"uninspected -- this is not egress control.",
		"You were asked for your sudo password once; macOS may have asked once more",
		"to confirm the trust change.",
	)
	// api.meta.ai is in every provider's rows, Claude Code's included, so this
	// holds whichever provider was installed.
	a.note(
		"Your browser's api.meta.ai traffic passes through the relay and is decrypted too:",
		"it carries no session header, so it is skipped and nothing of it is sent, but it",
		fmt.Sprintf("is kept raw in the local trace for %d days, as claude.ai traffic is.", devconfig.RetentionDays()),
	)
	if o.Entry != nil && slices.Contains(o.Entry.Providers, "codex") {
		a.note(
			"The relay decrypts chatgpt.com traffic from browsers and the ChatGPT app.",
			fmt.Sprintf("That traffic is kept raw in the local trace for %d days.", devconfig.RetentionDays()),
			"Supported chats with a valid conversation or first-message ID are recorded",
			"under Codex privacy settings. Other requests do not create chat sessions.",
			"Codex model calls stay on telemetry until the relay sees a Codex call.",
		)
	}
}

// printSystemPACNotActive covers NotAttempted/Declined/Failed on darwin,
// where the library DOES have manual commands to print. The extended
// disclosure paragraph only prints for Declined/Failed: NotAttempted means
// nothing was even asked (no controlling terminal), so nothing was disclosed
// or risked yet.
func (a *app) printSystemPACNotActive(o activation.Outcome, stays string) {
	reason := string(o.Class)
	if o.Reason != "" {
		reason += ": " + o.Reason
	}
	a.adminPending = true
	fields := map[string]any{"manual": o.Manual}
	if o.Class == activation.NeedsAdmin {
		a.adminStep(fields, o.AdminPlan)
	}
	a.nextRowStep = &rowStepOverride{status: "needs_admin", fields: fields}
	a.row("system PAC", "NOT activated (%s); %s", reason, stays)
	for _, cmd := range o.Manual {
		a.row("", "  %s", cmd)
	}
	if o.Class == activation.NotAttempted || o.Class == activation.NeedsAdmin {
		return
	}
	a.note(
		"Once activated, desktop apps and browser sessions on this machine's governed",
		"hosts would pass through a local relay that decrypts them with an",
		"OpenBox-held key. A protected key and administrator approval are required.",
		"If Relay is unavailable, verify that normal network settings were restored.",
	)
}

// reportSystemPAC is `openbox doctor`'s system-PAC row. LiveSystemPAC is
// read-only and asks for no elevation, but it still shells out to
// networksetup -- so this only calls it when a SystemEntry record exists,
// i.e. this machine attempted activation at least once. A fresh machine (and
// every one of this package's own test fixtures, none of which create a
// SystemEntry) never reaches the exec call.
func (a *app) reportSystemPAC() {
	home := a.homeDir()
	entry, err := activation.LoadSystemEntry(home)
	if err != nil {
		fmt.Fprintf(a.stdout, "\nSystem PAC (desktop apps and browsers, macOS only)\n")
		a.row("record", "unreadable: %v", err)
		return
	}
	if entry == nil {
		return
	}
	fmt.Fprintf(a.stdout, "\nSystem PAC (desktop apps and browsers, macOS only)\n")
	state := systemPACRecordState(*entry)
	a.row("record", "%s", state)
	traceDoctorFinding("system-pac:record", state, entry.PACURL)
	if entry.CATrust != nil {
		trusted := "no"
		if ok, err := activation.CATrustVerified(context.Background(), systemPACRunner, *entry.CATrust); err != nil {
			trusted = "unknown: " + err.Error()
		} else if ok {
			trusted = "yes (SHA-1 " + entry.CATrust.SHA1 + ")"
		}
		a.row("cert trusted", "%s", trusted)
	}
	live, err := liveSystemPACFn(context.Background(), systemPACRunner)
	if err != nil {
		a.row("live read", "FAILED: %v", err)
		return
	}
	if len(live) == 0 {
		a.row("live read", "no enabled network services found")
		return
	}
	recorded := map[string]bool{}
	for _, sc := range entry.Scopes {
		recorded[sc.Service] = true
	}
	for _, scope := range live {
		state := "off"
		switch {
		case scope.Enabled && scope.URLPresent && entry.PACURL != "" && scope.URL == entry.PACURL:
			state = "ours"
		case scope.URLPresent && scope.Enabled:
			state = "not ours"
		}
		note := ""
		if entry.PACActivated && recorded[scope.Service] && state != "ours" {
			note = "  DRIFT: recorded as ours, live value is not"
		}
		a.row(scope.Service, "%s%s", state, note)
	}
}

// systemPACRecordState renders SystemEntry's four-outcome-plus-pending shape
// as one word (or a short phrase), for doctor's "record" row.
func systemPACRecordState(entry activation.SystemEntry) string {
	switch {
	case entry.Pending:
		return "PENDING (an interrupted run; re-run `openbox init` to reconcile)"
	case entry.PACActivated:
		return "activated"
	case entry.Declined:
		return "declined"
	case entry.Failed:
		return "failed: " + entry.Reason
	default:
		return "not attempted"
	}
}

// manualOrFingerprint is the removal command list the deactivate report
// prints: the library's own, or the fingerprint delete built from the record.
func manualOrFingerprint(entry *activation.SystemEntry, manual []string) []string {
	if len(manual) > 0 || entry == nil || entry.CATrust == nil {
		return manual
	}
	return []string{fmt.Sprintf("sudo security delete-certificate -Z %s %s", entry.CATrust.SHA1, entry.CATrust.Keychain)}
}

// adminCommand is the step the app runs as root, through the administrator
// dialog, to apply plan; admin-finalize closes it afterwards.
func adminCommand(plan activation.AdminPlanRef) []string {
	return append([]string{"openbox"}, adminApplyArgs(plan)...)
}

// adminApplyArgs is the admin-apply command line that applies plan and
// nothing found in its place.
func adminApplyArgs(plan activation.AdminPlanRef) []string {
	return []string{"admin-apply", "--plan", plan.Path, "--plan-sha256", plan.SHA256, "--purpose", plan.Purpose}
}

// adminPlanNames is how the machine protocol names a plan to raise. The app
// reads the plan itself: what a program in the developer's home says of it is
// no evidence.
func adminPlanNames(plan activation.AdminPlanRef) map[string]any {
	return map[string]any{"plan": plan.Path, "command": adminCommand(plan)}
}

// Desktop runs the first named step, verifies it, then retries uninstall to
// inventory what remains. Only that step may proceed under the lifecycle lock.
func (a *app) adminPlanFields(fields map[string]any, plan activation.AdminPlanRef) {
	if s := a.protection; s != nil && s.Phase == "uninstalling" && s.AdminPlan == "" {
		s.AdminPlan = plan.Path
	}
	maps.Copy(fields, adminPlanNames(plan))
	fields["finalize"] = []string{"openbox", "admin-finalize", "--plan", plan.Path}
}

// adminStep adds the admin plan to a needs_admin step's fields and to the
// run's follow-ups.
func (a *app) adminStep(fields map[string]any, plan activation.AdminPlanRef) {
	a.adminPlanFields(fields, plan)
	a.followUp("admin", "approve the system proxy and CA trust change as an administrator", adminPlanNames(plan))
}

// planSystemPACDeactivation is deactivateSystemPAC without a terminal: the
// record is kept and an admin plan written; the CA files stay until
// admin-finalize confirms the trust is gone. It reports keepRecord true.
func (a *app) planSystemPACDeactivation(home string, entry *activation.SystemEntry) bool {
	report, err := activation.PlanSystemPACDeactivation(home, *entry)
	if err != nil {
		if a.managedRelay {
			// No plan was written, so there is no administrator step to wait for.
			fmt.Fprintf(a.stderr, "Relay cleanup pending: %v\n", err)
			a.relayCleanupErr = err
			return true
		}
		a.printSystemPACDeactivateFailed(entry, err.Error(), nil)
		return true
	}
	if report.Class == "" {
		if err := activation.ClearSystemEntry(home); err != nil {
			fmt.Fprintf(a.stderr, "warning: could not clear the system PAC record: %v\n", err)
		}
		return false
	}
	a.adminPending = true
	fields := map[string]any{"manual": report.Manual}
	if report.Class == activation.NeedsAdmin {
		a.adminStep(fields, report.AdminPlan)
	}
	a.nextRowStep = &rowStepOverride{status: "needs_admin", fields: fields}
	a.row("system PAC", "waiting for an administrator to restore the system proxy and remove the CA trust")
	a.row("", "the CA and the activation record stay until that step is confirmed")
	return true
}
