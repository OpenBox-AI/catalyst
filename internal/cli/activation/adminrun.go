package activation

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// NeedsAdmin is the outcome of a run that could not ask for elevation itself
// (the desktop app has no terminal): the pending record and an admin plan are
// written, and the privileged writes wait for admin-apply.
const NeedsAdmin OutcomeClass = "needs_admin"

// CACommonName is the transport CA's subject common name; root refuses to
// trust a certificate without it.
const CACommonName = caCommonName

// writeAdminPlanFn is WriteAdminPlan; a seam so a test can assert the pending
// record is on disk before the plan file is created.
var writeAdminPlanFn = WriteAdminPlan

// AdminCA names the administrator-controlled public certificate. Managed
// activation uses the protected relay directory, legacy activation a checked
// copy. Deactivation may have no certificate left.
type AdminCA struct {
	PEM  []byte
	Path string
	SHA1 string
	// VerifyTLS verifies the managed listener after SSL trust and before PAC writes.
	VerifyTLS func() error
}

// AdminOpResult is one operation's outcome, for the event stream.
type AdminOpResult struct {
	Op     AdminOp
	Status string // applied | skipped | failed | rolled_back | missing
	Detail string
}

// planSystemPACActivationDarwin records pending activation for a separate
// administrator step. Nothing here runs sudo.
func planSystemPACActivationDarwin(ctx context.Context, run Runner, plan Plan) (Outcome, error) {
	if want := filepath.Join(plan.HomeDir, ".openbox"); !plan.ManagedRelay && filepath.Dir(filepath.Clean(plan.CAPath)) != want {
		return recordPreflightOutcome(plan, Failed, fmt.Sprintf("the transport CA is at %s; the administrator step "+
			"from the OpenBox app trusts only the CA under %s, so unset OPENBOX_HOME or run `openbox init` in a terminal",
			plan.CAPath, want))
	}
	services, err := listEnabledServicesDarwin(ctx, run)
	if err != nil {
		return recordPreflightOutcome(plan, Failed, fmt.Sprintf("listing network services: %v", err))
	}
	live := map[string]ScopeState{}
	for _, svc := range services {
		state, err := getAutoProxyDarwin(ctx, run, svc)
		if err != nil {
			return recordPreflightOutcome(plan, Failed,
				fmt.Sprintf("reading current auto-proxy state for %s: %v", svc, err))
		}
		live[svc] = state
	}
	existing, err := LoadSystemEntry(plan.HomeDir)
	if err != nil {
		return Outcome{}, err
	}
	id, err := NewAdminPlanID()
	if err != nil {
		return Outcome{}, err
	}
	scopes := reconcileScopes(existing, services, live, plan.PACURL)
	entry := &SystemEntry{
		Schema:       systemEntrySchema,
		Pending:      true,
		AdminPlan:    id,
		PACURL:       plan.PACURL,
		Providers:    plan.Providers,
		Scopes:       scopes,
		ManagedRelay: plan.ManagedRelay,
	}
	var ops []AdminOp
	if plan.ManagedRelay {
		// Preserve the prior identity until the user verifies the replacement.
		if existing != nil {
			entry.CATrust = existing.CATrust
		}
		if len(scopes) == 0 {
			return Outcome{}, errors.New("activation: no enabled services for the managed relay")
		}
	} else {
		sha1, err := sha1Fingerprint(plan.CAPEM)
		if err != nil {
			return Outcome{}, err
		}
		entry.CATrust = &CATrustState{SHA1: sha1, CAPath: plan.CAPath, Keychain: systemKeychainPath}
		if existing != nil && existing.CATrust != nil && existing.CATrust.SHA1 != "" && existing.CATrust.SHA1 != sha1 {
			ops = append(ops, AdminOp{Kind: AdminOpDeleteCA, Args: map[string]string{"sha1": existing.CATrust.SHA1}})
		}
	}
	ops = append(ops, activationOps(*entry)...)
	// Record before write, as in the terminal flow: the pending record names
	// this plan before the plan exists, so an interrupted run always leaves a
	// trail a later run can reconcile from.
	if err := persistSystemEntry(plan.HomeDir, entry); err != nil {
		return Outcome{}, err
	}
	written, err := writeAdminPlanFn(plan.HomeDir, AdminPlan{ID: id, Purpose: AdminPurposeActivate, Ops: ops})
	if err != nil {
		return Outcome{}, err
	}
	return Outcome{Class: NeedsAdmin, Reason: "needs administrator approval", Manual: manualCommandsDarwin(),
		Entry: entry, AdminPlan: written.Ref()}, nil
}

// PlanSystemPACDeactivation is DeactivateSystemPAC without a terminal: the
// record is kept and names a new admin plan that restores every scope and
// removes the CA trust. Nothing here runs sudo.
func PlanSystemPACDeactivation(homeDir string, entry SystemEntry) (Report, error) {
	if currentGOOS != "darwin" {
		return deactivateSystemPACUnsupported(), nil
	}
	if len(entry.Scopes) > 0 {
		if err := ValidateLoopbackPACURL(entry.PACURL); err != nil {
			return Report{}, fmt.Errorf("activation: refusing to plan proxy restoration from an invalid recorded PAC URL: %w", err)
		}
	}
	id, err := NewAdminPlanID()
	if err != nil {
		return Report{}, err
	}
	var ops []AdminOp
	for _, sc := range entry.Scopes {
		if err := validateArgvSafe(sc.Service); err != nil {
			return Report{}, err
		}
		ops = append(ops, AdminOp{Kind: AdminOpRestoreScope, Args: map[string]string{"service": sc.Service}})
	}
	if entry.CATrust != nil && entry.CATrust.SHA1 != "" {
		ops = append(ops, AdminOp{Kind: AdminOpUntrustCA, Args: map[string]string{"sha1": entry.CATrust.SHA1}})
	}
	if entry.ManagedRelay && len(ops) == 0 {
		entry.Schema = systemEntrySchema
		ops = append(ops, AdminOp{Kind: AdminOpRetireRelay})
	}
	manual := manualDeactivateCommandsDarwin(entry)
	if len(ops) == 0 {
		return Report{}, nil
	}
	entry.AdminPlan = id
	if err := persistSystemEntry(homeDir, &entry); err != nil {
		return Report{}, err
	}
	written, err := writeAdminPlanFn(homeDir, AdminPlan{ID: id, Purpose: AdminPurposeDeactivate, Ops: ops})
	if err != nil {
		return Report{}, err
	}
	return Report{Class: NeedsAdmin, Reason: "needs administrator approval", Manual: manual, AdminPlan: written.Ref()}, nil
}

// PendingSystemPACPlan returns the live administrator plan or replaces an
// expired or missing lifecycle plan from the same recorded routing facts.
func PendingSystemPACPlan(homeDir string, entry SystemEntry, purpose string, now time.Time) (AdminPlanRef, error) {
	if _, err := hex.DecodeString(entry.AdminPlan); err != nil || len(entry.AdminPlan) != 32 {
		return AdminPlanRef{}, errors.New("activation: no pending administrator plan")
	}
	path := filepath.Join(AdminDir(homeDir), "plan-"+entry.AdminPlan+".json")
	if plan, err := LoadOwnAdminPlan(path, homeDir); err == nil &&
		plan.ID == entry.AdminPlan && plan.Purpose == purpose && plan.CheckFresh(now) == nil &&
		(!entry.ManagedRelay || purpose != AdminPurposeActivate || ValidateManagedActivation(entry, plan) == nil) {
		return plan.Ref(), nil
	}
	if purpose == AdminPurposeDeactivate {
		report, err := PlanSystemPACDeactivation(homeDir, entry)
		return report.AdminPlan, err
	}
	if purpose != AdminPurposeActivate || !entry.Pending || (!entry.ManagedRelay && entry.CATrust == nil) ||
		ValidateLoopbackPACURL(entry.PACURL) != nil || len(entry.Scopes) == 0 {
		return AdminPlanRef{}, errors.New("activation: cannot renew this administrator plan")
	}
	// Keep the exact original PAC states while renewing the request.
	ops := activationOps(entry)
	plan, err := writeAdminPlanFn(homeDir, AdminPlan{Purpose: purpose, Ops: ops})
	if err != nil {
		return AdminPlanRef{}, err
	}
	entry.AdminPlan = plan.ID
	if err := persistSystemEntry(homeDir, &entry); err != nil {
		return AdminPlanRef{}, err
	}
	return plan.Ref(), nil
}

func activationOps(entry SystemEntry) []AdminOp {
	ops := []AdminOp{{Kind: AdminOpTrustCA}}
	for _, scope := range entry.Scopes {
		ops = append(ops, AdminOp{Kind: AdminOpSetScope, Args: map[string]string{
			"service": scope.Service, "pac_url": entry.PACURL,
		}})
	}
	return ops
}

func managedRelayCAPath() string {
	return filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), "relay", "root.pem")
}

// BindManagedRelay records the administrator-provisioned identity in memory.
// Only successful user-side finalization may persist it.
func BindManagedRelay(entry *SystemEntry, ca AdminCA) error {
	if entry == nil || !entry.ManagedRelay || !entry.Pending || ca.Path != managedRelayCAPath() {
		return errors.New("activation: invalid managed relay CA binding")
	}
	sha1, err := sha1Fingerprint(ca.PEM)
	if err != nil || (ca.SHA1 != "" && ca.SHA1 != sha1) {
		return errors.New("activation: invalid managed relay CA fingerprint")
	}
	entry.CATrust = &CATrustState{SHA1: sha1, CAPath: ca.Path, Keychain: systemKeychainPath}
	return nil
}

// ValidateManagedActivation checks the requested operation order before
// provisioning or retiring a CA. The caller independently checks ownership,
// freshness, policy and live routing before making privileged changes.
func ValidateManagedActivation(entry SystemEntry, ap AdminPlan) error {
	if err := ValidateLoopbackPACURL(entry.PACURL); err != nil {
		return err
	}
	if !entry.ManagedRelay || !entry.Pending || entry.AdminPlan == "" || entry.AdminPlan != ap.ID ||
		ap.Purpose != AdminPurposeActivate || len(entry.Scopes) == 0 ||
		!slices.EqualFunc(ap.Ops, activationOps(entry), func(a, b AdminOp) bool {
			return a.Kind == b.Kind && maps.Equal(a.Args, b.Args)
		}) {
		return errors.New("activation: managed relay requires SSL trust followed by all recorded PAC scopes")
	}
	return nil
}

// CancelPendingPACDeactivation invalidates a confirmed-unused plan without
// changing network settings. Its caller verifies the active system readback.
func CancelPendingPACDeactivation(homeDir, expectedID string) error {
	entry, err := LoadSystemEntry(homeDir)
	if err != nil {
		return err
	}
	if entry == nil || entry.AdminPlan != expectedID || !entry.PACActivated || entry.Pending {
		return errors.New("activation: the system proxy operation changed")
	}
	entry.AdminPlan = ""
	return persistSystemEntry(homeDir, entry)
}

// asRoot runs every command as given, dropping the `sudo -n` runWrite puts in
// front of a privileged write. ApplyAdminPlan's caller has already refused to
// run unless the process is root, which is exactly when runWrite would not
// add it, so the commands are the ones the terminal flow runs, nothing more.
func asRoot(run Runner) Runner {
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "sudo" && len(args) > 1 && args[0] == "-n" {
			return run(ctx, args[1], args[2:]...)
		}
		return run(ctx, name, args...)
	}
}

// ApplyAdminPlan runs a validated plan as root. It checks the plan against the
// record before running anything: the record must name this plan, the plan
// must be fresh, and the CA root re-derived must be the one the record
// pinned. Then, in the terminal flow's order, it removes a superseded CA,
// trusts root's own copy of the CA and reads the trust back, and points each
// recorded, still-enabled service at the loopback PAC with a read-back,
// rolling back every applied scope and the trust on any failure. A
// deactivation restores each recorded scope still pointing at OpenBox and
// removes the trust. It never writes a file.
func ApplyAdminPlan(ctx context.Context, run Runner, ap AdminPlan, entry *SystemEntry, ca AdminCA, now time.Time, report func(AdminOpResult)) error {
	if err := ap.CheckFresh(now); err != nil {
		return err
	}
	if entry == nil || entry.AdminPlan == "" || entry.AdminPlan != ap.ID {
		return fmt.Errorf("activation: no activation record names this plan; run the step again from OpenBox")
	}
	run = asRoot(run)
	if ap.Purpose == AdminPurposeDeactivate {
		for _, op := range ap.Ops {
			if op.Kind == AdminOpRestoreScope {
				if err := ValidateLoopbackPACURL(entry.PACURL); err != nil {
					return fmt.Errorf("activation: refusing to restore proxy scopes from an invalid recorded PAC URL: %w", err)
				}
				break
			}
		}
		return applyDeactivation(ctx, run, ap, entry, ca, report)
	}
	if !entry.Pending {
		return fmt.Errorf("activation: the activation this plan belongs to is not pending")
	}
	if err := ValidateLoopbackPACURL(entry.PACURL); err != nil {
		return err
	}
	if entry.ManagedRelay {
		if err := ValidateManagedActivation(*entry, ap); err != nil {
			return err
		}
		if ca.VerifyTLS == nil || ca.SHA1 == "" {
			return errors.New("activation: managed relay requires a CA fingerprint and TLS verification")
		}
		if err := BindManagedRelay(entry, ca); err != nil {
			return err
		}
	}
	if entry.CATrust == nil || ca.SHA1 == "" || ca.SHA1 != entry.CATrust.SHA1 {
		return fmt.Errorf("activation: the transport CA changed since this plan was written; run the step again from OpenBox")
	}
	for _, op := range ap.Ops {
		if op.Kind == AdminOpSetScope && op.Args["pac_url"] != entry.PACURL {
			return fmt.Errorf("activation: the plan's PAC URL %q is not the recorded one", op.Args["pac_url"])
		}
		if op.Kind == AdminOpRestoreScope || op.Kind == AdminOpUntrustCA {
			return fmt.Errorf("activation: an activation plan cannot hold %s", op.Kind)
		}
	}
	services, err := listEnabledServicesDarwin(ctx, run)
	if err != nil {
		return fmt.Errorf("activation: listing network services: %w", err)
	}

	trusted := false
	var applied []ProxyScope
	fail := func(op AdminOp, cause error) error {
		report(AdminOpResult{Op: op, Status: "failed", Detail: cause.Error()})
		rollbackScopesDarwin(ctx, run, applied, entry.PACURL, true)
		for i := len(applied) - 1; i >= 0; i-- {
			report(AdminOpResult{Op: AdminOp{Kind: AdminOpRestoreScope, Args: map[string]string{"service": applied[i].Service}}, Status: "rolled_back"})
		}
		if trusted {
			_, _ = runWrite(ctx, run, "security", "remove-trusted-cert", "-d", ca.Path)
			report(AdminOpResult{Op: AdminOp{Kind: AdminOpUntrustCA, Args: map[string]string{"sha1": ca.SHA1}}, Status: "rolled_back"})
		}
		return fmt.Errorf("activation: %s: %w", op.Kind, cause)
	}
	for _, op := range ap.Ops {
		switch op.Kind {
		case AdminOpDeleteCA:
			present, err := catTrustPresentDarwin(ctx, run, op.Args["sha1"])
			if err != nil {
				return fail(op, err)
			}
			if !present {
				report(AdminOpResult{Op: op, Status: "skipped", Detail: "not in the System keychain"})
				continue
			}
			if _, err := runWrite(ctx, run, "security", "delete-certificate", "-Z", op.Args["sha1"], systemKeychainPath); err != nil {
				return fail(op, err)
			}
			report(AdminOpResult{Op: op, Status: "applied"})
		case AdminOpTrustCA:
			if err := validateArgvSafe(ca.Path); err != nil {
				return fail(op, err)
			}
			if _, err := runWrite(ctx, run, "security", "add-trusted-cert", "-d", "-r", "trustRoot", "-p", "ssl", "-k", systemKeychainPath, ca.Path); err != nil {
				return fail(op, err)
			}
			trusted = true
			verified, err := sslTrustVerifiedDarwin(ctx, run, ca.SHA1)
			if err != nil {
				return fail(op, err)
			}
			if !verified {
				return fail(op, fmt.Errorf("trust did not verify: expected SSL-only administrator trust for %s", ca.SHA1))
			}
			if entry.ManagedRelay {
				if err := ca.VerifyTLS(); err != nil {
					return fail(op, fmt.Errorf("managed relay TLS verification: %w", err))
				}
			}
			report(AdminOpResult{Op: op, Status: "applied"})
		case AdminOpSetScope:
			svc := op.Args["service"]
			idx := slices.IndexFunc(entry.Scopes, func(sc ProxyScope) bool { return sc.Service == svc })
			if idx < 0 || !slices.Contains(services, svc) {
				return fail(op, fmt.Errorf("%q is not a recorded, enabled network service", svc))
			}
			if err := applyScopeDarwin(ctx, run, entry.Scopes[idx], entry.PACURL); err != nil {
				// applyScopeDarwin may have written this scope before its
				// read-back failed; restore it along with the others.
				applied = append(applied, entry.Scopes[idx])
				return fail(op, err)
			}
			applied = append(applied, entry.Scopes[idx])
			report(AdminOpResult{Op: op, Status: "applied"})
		}
	}
	return nil
}

func applyDeactivation(ctx context.Context, run Runner, ap AdminPlan, entry *SystemEntry, ca AdminCA, report func(AdminOpResult)) error {
	for _, op := range ap.Ops {
		switch op.Kind {
		case AdminOpRestoreScope:
			svc := op.Args["service"]
			idx := slices.IndexFunc(entry.Scopes, func(sc ProxyScope) bool { return sc.Service == svc })
			if idx < 0 {
				return fmt.Errorf("activation: %q is not a recorded network service", svc)
			}
			state, err := getAutoProxyDarwin(ctx, run, svc)
			if err != nil {
				report(AdminOpResult{Op: op, Status: "failed", Detail: err.Error()})
				return fmt.Errorf("activation: reading live state for %s: %w", svc, err)
			}
			if !state.URLPresent || state.URL != entry.PACURL {
				report(AdminOpResult{Op: op, Status: "skipped", Detail: "its auto-proxy URL is not OpenBox's; left alone"})
				continue
			}
			if err := restoreScopeDarwin(ctx, run, entry.Scopes[idx], entry.PACURL, true); err != nil {
				report(AdminOpResult{Op: op, Status: "failed", Detail: err.Error()})
				return fmt.Errorf("activation: restoring %s: %w", svc, err)
			}
			report(AdminOpResult{Op: op, Status: "applied"})
		case AdminOpUntrustCA:
			sha1 := op.Args["sha1"]
			if entry.CATrust == nil || entry.CATrust.SHA1 != sha1 {
				return fmt.Errorf("activation: the plan's CA %s is not the recorded one", sha1)
			}
			present, err := catTrustPresentDarwin(ctx, run, sha1)
			if err != nil {
				report(AdminOpResult{Op: op, Status: "failed", Detail: err.Error()})
				return err
			}
			if !present {
				report(AdminOpResult{Op: op, Status: "skipped", Detail: "not in the System keychain"})
				continue
			}
			if ca.SHA1 == sha1 && ca.Path != "" {
				if _, err := runWrite(ctx, run, "security", "remove-trusted-cert", "-d", ca.Path); err != nil {
					report(AdminOpResult{Op: op, Status: "failed", Detail: err.Error()})
					return err
				}
			}
			if _, err := runWrite(ctx, run, "security", "delete-certificate", "-Z", sha1, systemKeychainPath); err != nil {
				report(AdminOpResult{Op: op, Status: "failed", Detail: err.Error()})
				return err
			}
			report(AdminOpResult{Op: op, Status: "applied"})
		default:
			return fmt.Errorf("activation: a deactivation plan cannot hold %s", op.Kind)
		}
	}
	return nil
}

// FinalizeAdminPlan is the unprivileged close of an admin plan: it re-reads
// the live system proxy and System keychain, reports each operation applied
// or missing, and updates the record through the ordinary writer. An
// activation confirmed in full becomes active; a deactivation confirmed in
// full clears the record. An incomplete check preserves both the pending
// record and plan so the developer can retry approval or finish manually.
// Only a confirmed plan is deleted.
func FinalizeAdminPlan(ctx context.Context, run Runner, ap AdminPlan, homeDir string) ([]AdminOpResult, bool, error) {
	return FinalizeAdminPlanWithCleanup(ctx, run, ap, homeDir, nil)
}

// FinalizeAdminPlanWithCleanup retains the pending plan until the caller has
// verified machine-owned Relay state and removed obsolete account files.
func FinalizeAdminPlanWithCleanup(ctx context.Context, run Runner, ap AdminPlan, homeDir string, cleanup func() error) ([]AdminOpResult, bool, error) {
	entry, err := LoadSystemEntry(homeDir)
	if err != nil {
		return nil, false, err
	}
	if entry == nil || entry.AdminPlan != ap.ID {
		return nil, false, fmt.Errorf("activation: no activation record names this plan")
	}
	if entry.ManagedRelay && ap.Purpose != AdminPurposeDeactivate {
		if err := ValidateManagedActivation(*entry, ap); err != nil {
			return nil, false, err
		}
		path := managedRelayCAPath()
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, false, err
		}
		if err := BindManagedRelay(entry, AdminCA{PEM: raw, Path: path}); err != nil {
			return nil, false, err
		}
	}
	live := map[string]ScopeState{}
	if states, err := liveSystemPACDarwin(ctx, run); err == nil {
		for _, s := range states {
			live[s.Service] = s
		}
	} else {
		return nil, false, fmt.Errorf("activation: reading the live system proxy: %w", err)
	}
	present := func(sha1 string) (bool, error) { return catTrustPresentDarwin(ctx, run, sha1) }

	confirmed := true
	results := make([]AdminOpResult, 0, len(ap.Ops))
	for _, op := range ap.Ops {
		ok := false
		switch op.Kind {
		case AdminOpRetireRelay:
			ok = entry.ManagedRelay && ap.Purpose == AdminPurposeDeactivate && cleanup != nil
		case AdminOpSetScope:
			s, exists := live[op.Args["service"]]
			ok = exists && s.URLPresent && s.URL == entry.PACURL && s.Enabled
		case AdminOpRestoreScope:
			s, exists := live[op.Args["service"]]
			idx := slices.IndexFunc(entry.Scopes, func(sc ProxyScope) bool { return sc.Service == op.Args["service"] })
			ok = exists && idx >= 0 && scopeStateMatchesPrior(s, entry.Scopes[idx])
		case AdminOpTrustCA:
			if entry.CATrust != nil {
				if ok, err = caTrustVerifiedDarwin(ctx, run, *entry.CATrust); err != nil {
					return nil, false, err
				}
			}
		case AdminOpUntrustCA, AdminOpDeleteCA:
			var p bool
			if p, err = present(op.Args["sha1"]); err != nil {
				return nil, false, err
			}
			ok = !p
		}
		status := "applied"
		if !ok {
			status, confirmed = "missing", false
		}
		results = append(results, AdminOpResult{Op: op, Status: status})
	}

	if !confirmed {
		return results, false, nil
	}

	if cleanup != nil {
		if err = cleanup(); err != nil {
			return results, false, err
		}
	}
	entry.AdminPlan = ""
	switch {
	case ap.Purpose == AdminPurposeDeactivate:
		err = ClearSystemEntry(homeDir)
	default:
		now := time.Now().UTC()
		entry.Pending, entry.Failed, entry.Reason = false, false, ""
		entry.PACActivated = true
		entry.ActivatedAt = now.Format(time.RFC3339)
		entry.ActivationID = now.Format(time.RFC3339Nano)
		err = persistSystemEntry(homeDir, entry)
	}
	if err != nil {
		return results, false, err
	}
	if err := os.Remove(ap.Path); err != nil && !os.IsNotExist(err) {
		return results, confirmed, fmt.Errorf("activation: removing %s: %w", ap.Path, err)
	}
	return results, confirmed, nil
}
