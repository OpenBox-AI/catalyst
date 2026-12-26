package main

import (
	"context"
	"fmt"
	"os"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// `openbox admin-finalize --plan <path> --json` closes an admin plan as the
// developer, after the administrator step: it checks the live system proxy
// and System keychain, records the outcome through the ordinary record
// writer, and deletes a confirmed plan. Incomplete plans remain retryable.
// After a confirmed removal it also deletes the
// transport CA, which uninstall kept until its trust was gone.
func (a *app) runAdminFinalize(args []string) int {
	fs := a.newFlagSet("openbox admin-finalize")
	planPath := fs.String("plan", "", "the admin plan the administrator step applied (required)")
	fs.Usage = func() {
		fmt.Fprintln(a.stderr, "usage: openbox admin-finalize --plan <path> --json")
		fmt.Fprintln(a.stderr, "Confirms an administrator step from live state and updates the activation record.")
		fs.PrintDefaults()
	}
	if _, ok := parseFlags(fs, args); !ok {
		return exitUsage
	}
	if fs.NArg() > 0 || *planPath == "" {
		fs.Usage()
		return exitUsage
	}
	if a.euid() == 0 {
		return a.machineError("is_root", exitUsage, "admin-finalize runs as you, not as root: it writes your activation record")
	}
	ap, err := activation.LoadOwnAdminPlan(*planPath, a.homeDir())
	if err != nil {
		return a.machineError("bad_plan", exitError, err.Error())
	}
	if s := a.protection; s != nil {
		if ap.Path != s.AdminPlan || (s.Phase == "uninstalling" &&
			ap.Purpose != activation.AdminPurposeRemoveHooks && ap.Purpose != activation.AdminPurposeDeactivate) {
			return a.machineError("bad_plan", exitError, "This administrator step does not belong to the current protection operation.")
		}
	}
	if a.desktopSetup != nil && (ap.SetupID != a.desktopSetup.ID || ap.Purpose != activation.AdminPurposeInstallHooks || ap.JevModel != a.desktopSetup.JevModel) {
		return a.machineError("bad_plan", exitError, "administrator plan does not belong to this setup")
	}
	if ap.HooksPlan() {
		// The managed files are read back; a confirmed install removes the
		// entries an older user-level install left, so each hook runs once.
		results, confirmed, err := finalizeHooksPlan(ap)
		for _, r := range results {
			a.step(r.Op.Kind, r.Status, r.Detail, adminOpFields(r.Op))
		}
		if err != nil {
			return a.machineError("finalize_failed", exitError, err.Error())
		}
		a.removeEmptyAdminDir(ap.Home)
		a.setResult("confirmed", confirmed)
		a.setResult("purpose", ap.Purpose)
		if !confirmed {
			return a.machineError("not_confirmed", exitError,
				"the administrator step did not complete; OpenBox's hooks are not in the managed files as planned. "+
					"Retry in OpenBox; anything installed before keeps working")
		}
		return exitOK
	}
	if a.managedRelay {
		if err := checkUserRelayTrust(context.Background()); err != nil {
			return a.machineError("not_confirmed", exitError, err.Error())
		}
	}
	if a.managedRelay && ap.Purpose == activation.AdminPurposeActivate {
		entry, err := activation.LoadSystemEntry(ap.Home)
		cert, readErr := os.ReadFile(managedRootPEM())
		if err != nil || entry == nil || !entry.ManagedRelay || entry.AdminPlan != ap.ID || readErr != nil || verifyRelayTLS(context.Background(), transport.DefaultAddr, cert, entry.Providers, true) != nil {
			return a.machineError("not_confirmed", exitError, "The protected relay did not verify. Retry approval or disable Relay.")
		}
	}
	var cleanup func() error
	if a.managedRelay {
		cleanup = func() error {
			if err := cleanupLegacyRelay(context.Background(), ap); err != nil {
				return fmt.Errorf("Relay cleanup pending. Retry administrator confirmation: %w", err)
			}
			return nil
		}
	}
	results, confirmed, err := activation.FinalizeAdminPlanWithCleanup(context.Background(), systemPACRunner, ap, ap.Home, cleanup)
	for _, r := range results {
		a.step(r.Op.Kind, r.Status, r.Detail, adminOpFields(r.Op))
	}
	if err != nil {
		return a.machineError("finalize_failed", exitError, err.Error())
	}
	if confirmed && !a.managedRelay && ap.Purpose == activation.AdminPurposeDeactivate && !keepProtectionRelayCA(*planPath) {
		a.purgeHeldBackCA()
	}
	a.removeEmptyAdminDir(ap.Home)
	a.setResult("confirmed", confirmed)
	a.setResult("purpose", ap.Purpose)
	if !confirmed {
		return a.machineError("not_confirmed", exitError,
			"the administrator step did not complete; the system proxy or CA trust is not as planned. "+
				"retry Continue in OpenBox, or finish the displayed terminal commands and Check again")
	}
	return exitOK
}

// purgeHeldBackCA deletes the transport CA uninstall kept for the
// administrator step.
func (a *app) purgeHeldBackCA() {
	openboxHome, err := devconfig.Home()
	if err != nil {
		fmt.Fprintf(a.stderr, "warning: cannot resolve the OpenBox home, so the CA was left: %v\n", err)
		return
	}
	cert, key := transport.CAPaths(openboxHome)
	for _, p := range []string{cert, key} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(a.stderr, "warning: could not delete %s: %v\n", p, err)
			continue
		}
		a.row("deleted", "%s", p)
	}
}

// removeEmptyAdminDir removes the admin plan directory once no plan is left.
func (a *app) removeEmptyAdminDir(home string) {
	dir := activation.AdminDir(home)
	if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
		_ = os.Remove(dir)
	}
}

// A lifecycle pause retains the same CA for reactivation. The exception is
// bound to the exact deactivation plan that belongs to the current pause.
func keepProtectionRelayCA(plan string) bool {
	home, err := devconfig.Home()
	if err != nil {
		return false
	}
	s, err := readProtection(home)
	return err == nil && s != nil && s.Phase == "pausing" &&
		s.Relay != nil && s.AdminPlan == plan
}
