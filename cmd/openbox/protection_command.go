package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/capturepause"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/protectionpause"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

const protectionCommand = "protection-lifecycle"

func protectionSupported() bool { return runtime.GOOS == "darwin" || runtime.GOOS == "windows" }

// protectionEligibility reports whether this device may pause OpenBox. The
// administrator-owned hook files are no reason to refuse: OpenBox's setup
// writes them itself, and a pause leaves them as they are (its hooks stand
// down under the pause's confirmed seal instead).
func protectionEligibility(home string) (bool, string) {
	if !protectionSupported() {
		return false, "Pause OpenBox is available on macOS and Windows."
	}
	refusal, configured := protectionOrgRefusal(home)
	if refusal != "" {
		return false, refusal
	}
	if !configured {
		return false, "Set up a coding agent with OpenBox first."
	}
	return true, ""
}

// protectionOrgRefusal is why an organization's configuration rules a pause
// out (managed OpenBox settings, or a coding agent set up other than in
// standalone mode), or "" when none does; configured reports whether any
// coding agent is set up in home.
func protectionOrgRefusal(home string) (refusal string, configured bool) {
	if devconfig.Managed().Present {
		return "This device has managed OpenBox settings.", false
	}
	for _, name := range provider.Supported() {
		path := filepath.Join(home, name, "dev.json")
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		configured = true
		if mode, err := devconfig.ResolveModeAt(path); err != nil || mode != devconfig.ModeStandalone {
			return "Pause is unavailable for organization or unverified configurations.", true
		}
	}
	return "", configured
}

func lockProtection(home string) (func(), error) {
	path := filepath.Join(home, ".protection.lock")
	info, err := os.Lstat(path)
	if err == nil && (!info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0)) {
		return nil, errors.New("invalid OpenBox protection lock")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	lock := flock.New(path, flock.SetPermissions(0600))
	ok, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("another OpenBox protection operation is in progress")
	}
	return func() { _ = lock.Close() }, nil
}

func (a *app) runProtectionLifecycle(args []string) int {
	if len(args) != 1 || !slices.Contains([]string{"status", "pause", "pause-for-quit", "resume"}, args[0]) || !a.machine {
		return a.errorf("usage: openbox protection-lifecycle status|pause|pause-for-quit|resume --json")
	}
	op := args[0]
	quitting := op == "pause-for-quit"
	if quitting {
		op = "pause"
	}
	home, err := devconfig.Home()
	if err != nil {
		return a.errorf("could not resolve OpenBox home")
	}
	if op != "status" {
		if code, stop := a.refuseInAgentSession(protectionCommand); stop {
			return code
		}
		if !protectionSupported() {
			return a.errorf("Pause OpenBox is available on macOS and Windows.")
		}
		if _, err := os.Lstat(home); err != nil {
			return a.errorf("Set up a coding agent with OpenBox first.")
		}
		unlock, err := lockProtection(home)
		if err != nil {
			return a.errorf("%v", err)
		}
		defer unlock()
	}
	s, err := readProtection(home)
	if s == nil && err == nil {
		a.setResult("phase", "active")
	}
	eligible, reason := protectionEligibility(home)
	a.setResult("eligible", eligible)
	a.setResult("reason", reason)
	if err != nil {
		a.setResult("phase", "recovery_required")
		return a.errorf("OpenBox could not read the protection operation. Its recovery files were kept.")
	}
	if s != nil && s.Phase == "uninstalling" {
		const reason = "Finish removing OpenBox before changing protection."
		a.setResult("phase", s.Phase)
		a.setResult("eligible", false)
		a.setResult("reason", reason)
		if op != "status" {
			return a.errorf("%s", reason)
		}
		return exitOK
	}
	if s != nil {
		a.setResult("phase", s.Phase)
		a.setResult("pending_admin", s.AdminPlan != "")
		a.setResult("resume_on_launch", s.ResumeOnLaunch)
		if s.AdminPlan != "" {
			a.setResult("plan", s.AdminPlan)
		}
	}
	if op == "status" {
		if s != nil && s.Phase == "paused" {
			if (!s.pauseSealed(home) && !s.managedEngineConfirmsPause()) || s.verifyPausedInstallation(a.homeDir()) != nil {
				return a.errorf("OpenBox could not verify the paused installation. Resume or repair it to restore protection.")
			}
		}
		return exitOK
	}
	userHome, code := a.gatewayHome()
	if userHome == "" {
		return code
	}
	if op == "resume" {
		if s == nil {
			// A pause whose record was lost (an abandoned pause that could not
			// retire its seal, say) can still hold a live seal generation.
			if err := protectionpause.Retire(home); err != nil {
				return a.errorf("Could not end the confirmed pause record. Resume again.")
			}
			return exitOK
		}
		if s.Phase == "pausing" {
			// A pause that did not finish (its administrator step was
			// cancelled, or it was interrupted) suspends every hook, so it is
			// rolled back as a failed pause is, never left pausing.
			if !a.undoPause(home, userHome) {
				return a.errorf("Pause did not finish, and OpenBox could not turn protection back on. Choose Resume OpenBox to finish.")
			}
			return exitOK
		}
		return a.resumeProtection(home, userHome, s)
	}
	if s != nil && s.Phase == "paused" && s.pauseSealed(home) {
		if err := s.verifyPaused(home, userHome); err != nil {
			return a.errorf("%v", err)
		}
		return exitOK
	}
	if !eligible {
		return a.errorf("%s", reason)
	}
	if s != nil && s.Phase == "resuming" {
		return a.errorf("Finish resuming OpenBox before pausing again.")
	}
	if phase, err := setupPending(); err != nil || phase["recovery_required"] == true {
		return a.errorf("Finish recovering OpenBox setup before pausing.")
	}
	fresh := s == nil || s.Phase == "preparing"
	if fresh {
		if s, err = beginProtection(home); err != nil {
			return a.errorf("Could not record the pause operation.")
		}
	}
	if !s.pauseSealed(home) {
		// The pause's one confirmation, before anything is checked or
		// detached; the seal binds the transaction just begun. A record an
		// earlier build wrote carries no seal and is confirmed again here.
		if err := a.sealPause(home, s); err != nil {
			if fresh {
				if retire := abandonProtection(home, s); retire != nil {
					// A plain message: the kept record, not the refusal's
					// machine code, is what the app must act on.
					return a.errorf("%s %s", err.Error(), abandonRefusal)
				}
			}
			return a.errorf("%v", err)
		}
	}
	if fresh {
		services, relay, refusal := protectionInventory(userHome, home)
		if refusal == "" {
			s.Services, s.Relay, s.InventorySaved = services, relay, true
			s.ResumeOnLaunch = quitting
			if err := s.save(home); err != nil {
				refusal = "Could not save the OpenBox services and routing state."
			}
		}
		if refusal != "" {
			if err := abandonProtection(home, s); err != nil {
				return a.errorf("%s %s", refusal, abandonRefusal)
			}
			return a.errorf("%s", refusal)
		}
	}
	if s.Phase == "paused" {
		if err := s.verifyPaused(home, userHome); err != nil {
			return a.errorf("%v", err)
		}
		return exitOK
	}
	a.setResult("phase", "pausing")
	pending, err := a.advancePause(home, userHome, s, quitting)
	if err != nil {
		return a.rollBackPause(home, userHome, err)
	}
	if !pending {
		a.setResult("phase", "paused")
	}
	return exitOK
}

// runPauseStep runs one named step of a pause after its confirmation. Tests
// replace it to stop a pause at that step.
var runPauseStep = func(_ string, step func() error) error { return step() }

// advancePause takes a confirmed pause from pausing to paused, or to a pending
// administrator step (pending). Any error it returns leaves a pause that did
// not finish, which the caller rolls back.
func (a *app) advancePause(home, userHome string, s *protectionRecord, quitting bool) (pending bool, err error) {
	if !quitting && s.ResumeOnLaunch {
		s.ResumeOnLaunch = false
		if err := s.save(home); err != nil {
			return false, errors.New("could not save the manual pause")
		}
	}
	a.setResult("resume_on_launch", s.ResumeOnLaunch)
	if !s.InventorySaved {
		return false, errors.New("the pause inventory was interrupted before OpenBox settings changed")
	}
	if err := capturepause.Start(home, s.Transaction, time.Now()); err != nil {
		return false, errors.New("could not record the start of the capture pause")
	}
	if err := runPauseStep("relay", func() (err error) {
		if s.Relay != nil && !s.RelayDetached {
			pending, err = a.pauseProtectionRelay(home, userHome, s)
		}
		return err
	}); err != nil || pending {
		return pending, err
	}
	if err := runPauseStep("detach", func() error {
		if s.FilesDetached {
			return nil
		}
		if err := a.detachProtectionFiles(userHome, home, s); err != nil {
			if link := (*setuptransaction.LinkError)(nil); errors.As(err, &link) {
				return link
			}
			return errors.New("could not detach OpenBox hooks or provider routing")
		}
		s.FilesDetached = true
		if err := s.save(home); err != nil {
			return errors.New("could not checkpoint the detached settings")
		}
		return nil
	}); err != nil {
		return false, err
	}
	if err := runPauseStep("pac", func() error {
		if addr := protectionRelayAddress(s.Services); runtime.GOOS == "darwin" && addr != "" {
			if err := verifyNoProtectionPAC(systemPACURL(addr)); err != nil {
				return errors.New("the system proxy may still depend on the relay")
			}
		}
		return nil
	}); err != nil {
		return false, err
	}
	if err := runPauseStep("services", func() error { return s.pauseServices(userHome) }); err != nil {
		return false, err
	}
	if err := runPauseStep("verify", func() error {
		if err := s.verifyPaused(home, userHome); err != nil {
			return errors.New("OpenBox could not verify that the installation is paused")
		}
		return nil
	}); err != nil {
		return false, err
	}
	s.Phase = "paused"
	if err := s.save(home); err != nil {
		return false, errors.New("could not checkpoint the paused state")
	}
	return false, nil
}

// rollBackPause turns protection back on after a confirmed pause stopped part
// way, through the Resume path: it retires the pause's seal, re-attaches the
// detached settings and returns the services. A pausing record suspends every
// hook, so it is never left behind. When the rollback cannot finish (it fails,
// or needs an administrator step), the record is left paused, which status
// reports as paused, for Resume to finish.
func (a *app) rollBackPause(home, userHome string, cause error) int {
	if a.undoPause(home, userHome) {
		return a.errorf("Pause did not finish; protection is on (%v).", cause)
	}
	return a.errorf("Pause did not finish, and OpenBox could not turn protection back on (%v). Choose Resume OpenBox to finish.", cause)
}

// undoPause runs Resume on a pause that did not finish and reports whether
// protection is back on. When it is not (Resume failed, or needs an
// administrator step), the record is left paused for Resume to finish.
func (a *app) undoPause(home, userHome string) bool {
	s, err := readProtection(home)
	code := exitError
	if err == nil && s != nil {
		code = a.resumeProtection(home, userHome, s)
	}
	// The rollback's own messages are not this command's answer.
	a.machineFail = nil
	if s, err = readProtection(home); code == exitOK && err == nil && s == nil {
		a.setResult("phase", "active")
		return true
	}
	if err == nil && s != nil {
		s.Phase = "paused"
		if err = s.save(home); err == nil {
			a.setResult("phase", "paused")
			a.setResult("pending_admin", s.AdminPlan != "")
			a.setResult("plan", s.AdminPlan)
		}
	}
	if err != nil {
		a.setResult("phase", "recovery_required")
	}
	return false
}

// protectionInventory records the background services and the system proxy
// routing a pause stops, or says why the device cannot be paused as it is.
func protectionInventory(userHome, home string) ([]protectionService, *activation.SystemEntry, string) {
	services, err := inventoryProtectionServices(userHome, home)
	if err != nil {
		return nil, nil, "Could not verify the OpenBox background services on this device."
	}
	relay, err := activation.LoadSystemEntry(userHome)
	if err != nil || (relay != nil && (runtime.GOOS != "darwin" || !relay.PACActivated || relay.Pending || relay.AdminPlan != "" || relay.CATrust == nil)) {
		return nil, nil, "Finish the pending system proxy change before pausing."
	}
	if relay != nil && !protectionRelayKnown(services, relay) {
		return nil, nil, "The configured Browser Chats relay could not be verified. Repair it before pausing."
	}
	if runtime.GOOS == "darwin" && relay == nil && protectionRelayAddress(services) != "" {
		if err := verifyNoProtectionPAC(systemPACURL(protectionRelayAddress(services))); err != nil {
			return nil, nil, "OpenBox could not confirm that the installed relay has no system proxy route. Repair Browser Chats before pausing."
		}
	}
	return services, relay, ""
}

// pauseProtectionRelay removes the system proxy route to the relay. It stops
// at the administrator step that does so (pending), and on the next run, once
// admin-finalize has proven the route gone, records the relay as detached.
func (a *app) pauseProtectionRelay(home, userHome string, s *protectionRecord) (pending bool, err error) {
	entry, err := activation.LoadSystemEntry(userHome)
	if err != nil {
		return false, errors.New("could not verify the current system proxy settings")
	}
	if entry == nil {
		// admin-finalize cleared the activation record after proving readback.
		if s.AdminPlan == "" {
			return false, errors.New("the system proxy record changed during Pause")
		}
		s.AdminPlan = ""
		s.RelayDetached = true
		// Managed finalization already removed the old user LaunchAgent.
		// Keep its saved routing but never try to suspend the deleted unit.
		if a.managedRelay || s.Relay.ManagedRelay {
			s.Services = slices.DeleteFunc(s.Services, isProtectionRelayService)
		}
		if err := s.save(home); err != nil {
			return false, errors.New("could not record the completed administrator step")
		}
		a.setResult("pending_admin", false)
		a.setResult("plan", "")
		return false, nil
	}
	if entry.PACURL != s.Relay.PACURL || entry.ManagedRelay != s.Relay.ManagedRelay || !sameProviderSet(entry.Providers, s.Relay.Providers) {
		return false, errors.New("the system proxy changed during the operation")
	}
	if entry.AdminPlan != "" {
		plan, err := activation.PendingSystemPACPlan(userHome, *entry, activation.AdminPurposeDeactivate, time.Now())
		if err != nil || plan.Path == "" {
			return false, errors.New("could not renew administrator approval to restore the system proxy")
		}
		return true, a.recordProtectionAdminStep(home, s, plan)
	}
	report, err := activation.PlanSystemPACDeactivation(userHome, *entry)
	if err != nil || report.Class != activation.NeedsAdmin || report.AdminPlan.Path == "" {
		return false, errors.New("could not prepare administrator approval to restore the system proxy")
	}
	return true, a.recordProtectionAdminStep(home, s, report.AdminPlan)
}

func (a *app) protectionAdminStep(home string, s *protectionRecord, plan activation.AdminPlanRef) int {
	if err := a.recordProtectionAdminStep(home, s, plan); err != nil {
		return a.errorf("Could not record the pending system proxy operation.")
	}
	return exitOK
}

// recordProtectionAdminStep saves plan as the administrator step the
// operation waits on, and reports it to the app.
func (a *app) recordProtectionAdminStep(home string, s *protectionRecord, plan activation.AdminPlanRef) error {
	s.AdminPlan = plan.Path
	if err := s.save(home); err != nil {
		return errors.New("could not record the pending system proxy operation")
	}
	a.setResult("plan", plan.Path)
	a.setResult("pending_admin", true)
	return nil
}

func (a *app) resumeProtection(home, userHome string, s *protectionRecord) int {
	// Retire the pause's seal before anything is restored: from here on no
	// copy of this record suspends a hook, so a Resume that stops part way
	// leaves the hooks checking.
	if err := protectionpause.Retire(home); err != nil {
		return a.errorf("Could not end the confirmed pause record. Resume again.")
	}
	if s.Phase == "preparing" {
		if err := os.Remove(protectionStatePath(home)); err != nil {
			return a.errorf("Could not reset the interrupted pause.")
		}
		a.setResult("phase", "active")
		return exitOK
	}
	if s.Relay != nil && !(a.managedRelay && s.RelayDetached && !s.Relay.ManagedRelay) && !protectionRelayKnown(s.Services, s.Relay) {
		return a.errorf("OpenBox could not verify which relay to restart.")
	}
	// A pause that stopped and could not roll back is left paused; before its
	// relay was detached it can still hold the pending proxy change.
	wasPausing := s.Phase == "pausing" || (s.Phase == "paused" && !s.RelayDetached)
	if wasPausing && s.Relay != nil {
		entry, err := activation.LoadSystemEntry(userHome)
		if err != nil {
			return a.errorf("Could not verify the interrupted proxy change.")
		}
		if entry != nil && entry.AdminPlan != "" {
			if s.Relay.CATrust == nil {
				return a.errorf("Could not verify the relay certificate needed to recover.")
			}
			path := s.Relay.CATrust.CAPath
			if s.Relay.ManagedRelay {
				path = managedRootPEM()
			}
			pem, err := os.ReadFile(path)
			// The pending deactivation itself disqualifies systemPACAlreadyActive.
			// Verify the saved active configuration before cancelling it.
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err != nil || entry.ManagedRelay != s.Relay.ManagedRelay || entry.PACURL != s.Relay.PACURL ||
				!sameProviderSet(entry.Providers, s.Relay.Providers) || entry.CATrust == nil || *entry.CATrust != *s.Relay.CATrust ||
				verifyRelayConfiguration(ctx, s.Relay, pem) != "" {
				return a.errorf("Finish the pending system proxy restoration before resuming.")
			}
			if err := activation.CancelPendingPACDeactivation(userHome, entry.AdminPlan); err != nil {
				return a.errorf("Could not cancel the unfinished system proxy operation.")
			}
		}
		s.AdminPlan = ""
	}
	if s.InventorySaved {
		// An older build may have left a paused journal without an interval.
		info, err := os.Stat(protectionStatePath(home))
		if err != nil || capturepause.Start(home, s.Transaction, info.ModTime()) != nil {
			return a.errorf("Could not recover the capture pause history.")
		}
	}
	s.Phase = "resuming"
	if err := s.save(home); err != nil {
		return a.errorf("Could not checkpoint the resume operation.")
	}
	a.setResult("phase", "resuming")

	if err := s.resumeServices(a, userHome, false); err != nil {
		// A pause can stop before moving a service. The helper accepts either
		// verified location, including an already restored LaunchAgent.
		return a.errorf("%v", err)
	}
	if err := s.restore(home); err != nil {
		return a.errorf("%s", resumeAdvice(err))
	}
	if s.Relay != nil {
		plan, err := a.resumeProtectionRelay(home, userHome, s.Relay)
		if err != nil {
			return a.errorf("%v", err)
		}
		if plan.Path != "" {
			return a.protectionAdminStep(home, s, plan)
		}
	}
	if err := s.resumeServices(a, userHome, true); err != nil {
		return a.errorf("%v", err)
	}
	dir, err := setuptransaction.Path(protectionRoot(home), s.Transaction)
	if err != nil {
		return a.errorf("Invalid OpenBox recovery reference.")
	}
	if err := setuptransaction.Finish(dir, "rolled_back"); err != nil {
		return a.errorf("Could not finish the OpenBox recovery operation.")
	}
	if s.InventorySaved {
		if err := capturepause.Finish(home, s.Transaction, time.Now()); err != nil {
			return a.errorf("Could not record the end of the capture pause.")
		}
	}
	if err := os.Remove(protectionStatePath(home)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return a.errorf("Could not clear the finished protection operation.")
	}
	a.setResult("phase", "active")
	a.setResult("resume_on_launch", false)
	a.setResult("pending_admin", false)
	a.setResult("plan", "")
	return exitOK
}

// A managed pause retires its CA. Only admin-apply may provision the next
// identity and start its system daemon, including for a pre-upgrade pause.
func (a *app) resumeProtectionRelay(home, userHome string, saved *activation.SystemEntry) (activation.AdminPlanRef, error) {
	managed := a.managedRelay || saved.ManagedRelay
	path, _ := transport.CAPaths(home)
	if managed {
		if saved.PACURL != systemPACURL(transport.DefaultAddr) || len(saved.Providers) == 0 {
			return activation.AdminPlanRef{}, errors.New("The saved Relay configuration is invalid.")
		}
		path = managedRootPEM()
	}
	pem, err := os.ReadFile(path)
	if err != nil && !(managed && os.IsNotExist(err)) {
		return activation.AdminPlanRef{}, errors.New("The relay certificate needed to resume is unavailable.")
	}
	entry, ready := systemPACAlreadyActive(userHome, saved.PACURL, pem, saved.Providers)
	if ready && entry.ManagedRelay == managed {
		return activation.AdminPlanRef{}, nil
	}
	if !managed {
		if fingerprint, err := activation.SHA1Fingerprint(pem); err != nil || saved.CATrust == nil || fingerprint != saved.CATrust.SHA1 {
			return activation.AdminPlanRef{}, errors.New("The relay certificate changed while OpenBox was paused.")
		}
	}
	if entry != nil {
		if entry.AdminPlan == "" || !entry.Pending || entry.ManagedRelay != managed || entry.PACURL != saved.PACURL ||
			(!managed && (entry.CATrust == nil || entry.CATrust.SHA1 != saved.CATrust.SHA1)) ||
			!sameProviderSet(entry.Providers, saved.Providers) || !slices.Equal(entry.Scopes, saved.Scopes) {
			return activation.AdminPlanRef{}, errors.New("The pending system proxy operation changed.")
		}
		plan, err := activation.PendingSystemPACPlan(userHome, *entry, activation.AdminPurposeActivate, time.Now())
		if err != nil || plan.Path == "" {
			return activation.AdminPlanRef{}, errors.New("Could not renew administrator approval to resume the relay.")
		}
		return plan, nil
	}
	ctx := context.Background()
	live, err := liveSystemPACFn(ctx, systemPACRunner)
	if err != nil || !protectionPACMatchesPrior(live, saved.Scopes) {
		return activation.AdminPlanRef{}, errors.New("The system proxy changed while OpenBox was paused. Restore its previous settings before resuming the relay.")
	}
	out, err := activateSystemPACFn(ctx, systemPACRunner, activation.Plan{
		HomeDir: userHome, PACURL: saved.PACURL, CAPath: path, CAPEM: pem, Providers: saved.Providers, DeferAdmin: true, ManagedRelay: managed,
	})
	if err != nil || out.Class != activation.NeedsAdmin || out.AdminPlan.Path == "" {
		return activation.AdminPlanRef{}, errors.New("Could not prepare administrator approval to resume the relay.")
	}
	return out.AdminPlan, nil
}

func protectionPACMatchesPrior(live []activation.ScopeState, prior []activation.ProxyScope) bool {
	if len(live) != len(prior) || len(prior) == 0 {
		return false
	}
	for _, saved := range prior {
		if !slices.ContainsFunc(live, func(now activation.ScopeState) bool {
			return now.Service == saved.Service && now.Enabled == saved.PriorEnabled &&
				now.URLPresent == saved.PriorURLPresent && (!now.URLPresent || now.URL == saved.PriorURL)
		}) {
			return false
		}
	}
	return true
}

// runWithProtectionLock serializes commands that may rewrite the same
// provider files, activation record or services. A paused uninstall can
// remove the hidden unit files without first re-enabling protection.
func (a *app) runWithProtectionLock(home string, args []string) int {
	if !protectionSupported() || !overlapsProtection(args) {
		return a.run(args)
	}
	unlock, err := lockProtection(home)
	if err == nil {
		unlock = a.trackUninstallLock(args, filepath.Join(home, ".protection.lock"), unlock)
		defer unlock()
		s, readErr := readProtection(home)
		// Check the actual parsed plan in runAdminFinalize. A matching word
		// elsewhere in argv need not be the plan the command will finalize.
		allowed := readErr == nil && (s == nil ||
			(args[0] == "uninstall" && s.canUninstall(a.homeDir())) ||
			(args[0] == "admin-finalize" && s.AdminPlan != ""))
		if allowed {
			a.protection = s
			defer func() { a.protection = nil }()
			return a.run(args)
		}
		switch {
		case readErr != nil:
			err = errors.New("OpenBox could not read the protection operation. Its recovery files were kept.")
		case s.Phase == "uninstalling":
			err = errors.New("Finish removing OpenBox before changing protection.")
		case args[0] == "uninstall":
			err = &machineInputError{code: "uninstall_protection_pending", exit: exitError,
				message: "A protection change is unfinished. Resume protection before retrying removal."}
		default:
			err = errors.New("Finish the OpenBox protection operation or resume OpenBox in Settings → General first.")
		}
	}
	if _, machine := machineArgs(args); machine {
		a.enterMachineMode()
	}
	return a.finishMachine(a.errorf("%v", err))
}

func overlapsProtection(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "init", "uninstall", "admin-finalize", adminHooksPlanCommand:
		return true
	case "relay":
		return len(args) > 1 && slices.Contains([]string{"enable", "disable"}, args[1])
	case "setup":
		return len(args) > 1 && slices.Contains([]string{"begin", "run", "verify", "commit", "rollback", "restart-lanes"}, args[1])
	}
	return false
}
