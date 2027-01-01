package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

// OpenBox's hooks live in each agent's admin-owned managed file (decision 1 of
// the trustworthy-checks plan): the agent, running as the developer, cannot
// switch them off without the developer's administrator password. Installing
// them is therefore always an administrator step:
//
//   - `openbox init` writes an admin plan naming the agents (install_hooks),
//     then asks for elevation: sudo in a macOS or Linux terminal, the UAC
//     prompt on Windows. Without a terminal on macOS (the desktop app) it
//     reports the plan as pending and the app runs its administrator dialog.
//   - The elevated `openbox admin-apply` first copies the engine into the
//     administrator-owned engine location (install_engine, managedhooks_engine.go),
//     then re-derives every entry from code, at that engine, and merges it
//     into the managed file; the plan names only the agent, the engine to
//     copy from (checked on the file) and, for Muse, a non-default home.
//   - The developer's own process then finalizes: it reads each managed file
//     back and, once OpenBox's entries are there, removes the entries an older
//     user-level install left (the migration, decision 9).
//
// There is no user-level fallback (decision 1), with one documented
// exception: Muse on macOS has no admin-owned hooks lane, so its user-level
// registration stays (devconfig.MuseNoMacLane).

// elevation is how an attempt to run the admin step ended.
type elevation int

const (
	elevationApplied  elevation = iota // the elevated step ran and exited 0
	elevationDeclined                  // the prompt was refused or the password not given
	elevationNeedsApp                  // no terminal on macOS: the desktop app runs the dialog
	elevationNotAdmin                  // this account cannot become an administrator here
	elevationFailed                    // the elevated step ran and failed, or could not start
)

// elevateFn runs `openbox admin-apply` on a plan as an administrator; a
// seam so tests never prompt or touch a system file.
var elevateFn = elevateAdminApply

// errNeedsAdministrator is decision 8's message: the install stops, saying
// it needs an administrator and naming the step to ask IT for.
func needsAdministratorMessage(tools []string) string {
	return fmt.Sprintf("installing OpenBox's hooks for %s needs an administrator: they go in files only an "+
		"administrator can change, so the agent cannot switch them off, and this account cannot approve that here. "+
		"Ask IT for one of these: an administrator enters their name and password at the OpenBox app's install "+
		"prompt (or runs `openbox init` with you in this terminal), or IT deploys OpenBox's managed hook files "+
		"with your device-management tool (deployments/managed in the OpenBox release). Nothing was changed",
		strings.Join(tools, ", "))
}

// managedInstallOps are the plan's operations for tools: one per agent that
// has an admin lane here, with Muse's home. The engine the entries run is the
// administrator-owned one, which the elevated side names itself.
func managedInstallOps(tools []string) []activation.AdminOp {
	var ops []activation.AdminOp
	for _, tool := range tools {
		if !devconfig.ManagedHooksFileHere(tool).HasLane() {
			continue
		}
		var args map[string]string
		if home := providers.ManagedHome(tool); home != "" {
			args = map[string]string{"openbox_home": home}
		}
		ops = append(ops, activation.AdminOp{Kind: activation.ManagedHookOp(tool, false), Args: args})
	}
	return ops
}

// installManagedHooks installs tool's hooks in its admin-owned file and
// migrates an older user-level install, through one administrator step. It
// reports false when the install must stop; the message is already printed.
//
// The same step copies the engine into the administrator-owned location the
// hooks run it from (engineInstallOps, first) and sets up the key approvals
// are signed with (approvalKeyInstallOps): what this account can do happens
// first, and what needs an administrator travels in the same plan, so an
// install or upgrade asks once.
func (a *app) installManagedHooks(tool string) bool {
	// Personal and organization setup both prepare their local configuration
	// before Desktop submits one administrator plan for all selected agents.
	if a.desktopSetup != nil {
		if !slices.Contains(a.desktopSetup.Selected, tool) {
			a.errorf("agent is outside this setup attempt")
			return false
		}
		return true
	}
	source, err := engineSourceWithCompanions()
	if err != nil {
		a.errorf("cannot find the engine to install for %s's hooks: %v", tool, err)
		return false
	}
	ops, err := engineInstallOps(source)
	if err != nil {
		a.errorf("cannot install %s as the hook engine: %v", source, err)
		return false
	}
	keyOps, err := approvalKeyInstallOps(devconfig.AdminEnginePath())
	if err != nil {
		a.errorf("%v. Nothing else was changed; run the same command again to retry", err)
		return false
	}
	mf := devconfig.ManagedHooksFileHere(tool)
	var tools []string
	switch {
	case !mf.HasLane():
		a.row("hooks", "%s: in your own settings (%s: %s)", tool, "no admin-owned hooks location on this system", mf.NoLaneReason)
		// No managed hook runs the engine, so it is copied only for the
		// approval key's administrator step, which runs it.
		if len(keyOps) == 0 {
			ops = nil
		}
	case managedUpToDate(tool) && !userHooksLeft(tool):
		a.row("hooks", "%s: installed in %s (administrator-owned)", tool, mf.Path)
	default:
		ops = append(ops, managedInstallOps([]string{tool})...)
		tools = []string{tool}
	}
	ops = append(ops, keyOps...)
	if len(ops) == 0 {
		return true
	}
	return a.runHooksPlan(activation.AdminPlan{Purpose: activation.AdminPurposeInstallHooks, Ops: ops}, tools)
}

// runHooksPlan writes the plan, raises it and finalizes it. A plan the
// desktop app must raise is left pending, reported as a follow-up.
func (a *app) runHooksPlan(plan activation.AdminPlan, tools []string) bool {
	// A plan for the engine or the approval key alone names them where a
	// message names the agents.
	names := tools
	if len(names) == 0 {
		names = []string{"approval signing"}
		if slices.ContainsFunc(plan.Ops, func(op activation.AdminOp) bool { return op.Kind == activation.AdminOpInstallEngine }) {
			names = []string{"the administrator-owned engine"}
		}
	}
	home := a.homeDir()
	written, err := activation.WriteAdminPlan(home, plan)
	if err != nil {
		a.errorf("cannot write the administrator plan: %v", err)
		return false
	}
	// Setup can restore its own changes but not an administrator's: the
	// journal learns which managed files this plan changes before any prompt,
	// so a rollback reports what it leaves behind.
	if plan.Purpose == activation.AdminPurposeInstallHooks {
		if err := setuptransaction.RecordAdminHooks(adminHooksEntries(written.ID, tools)); err != nil {
			_ = os.Remove(written.Path)
			a.errorf("cannot record the administrator step in setup's recovery journal: %v. Nothing was changed", err)
			return false
		}
	}
	verb, done := "install", "installed"
	if plan.Purpose == activation.AdminPurposeRemoveHooks {
		verb, done = "remove", "removed"
	}
	switch outcome, detail := elevateFn(a, written.Ref()); outcome {
	case elevationApplied:
	case elevationNeedsApp:
		a.adminPending = true
		fields := map[string]any{"tools": tools}
		a.hooksAdminStep(fields, written.Ref(), verb)
		a.step("managed_hooks", "needs_admin", "needs administrator approval", fields)
		a.row("hooks", "waiting for an administrator to approve the %s in the OpenBox app", verb)
		return true
	// Coded, so the desktop words a refusal as one rather than as a failure;
	// at a terminal it is the same error line errorf prints.
	case elevationNotAdmin:
		_ = os.Remove(written.Path)
		a.machineError(errCodeNotAdmin, exitError, needsAdministratorMessage(names))
		return false
	case elevationDeclined:
		_ = os.Remove(written.Path)
		a.machineError(errCodeCancelled, exitError, fmt.Sprintf("the administrator step was declined, so OpenBox's hooks were not %s for %s. "+
			"Nothing was changed; anything installed before keeps working. Run the same command again to retry", done, strings.Join(names, ", ")))
		return false
	default:
		_ = os.Remove(written.Path)
		a.errorf("the administrator step failed: %s. Nothing was changed by OpenBox's own hand", detail)
		return false
	}
	results, confirmed, err := finalizeHooksPlan(written)
	for _, r := range results {
		a.step(r.Op.Kind, stepStatus(r.Status), r.Detail, adminOpFields(r.Op))
	}
	if err != nil {
		a.errorf("the administrator step ran, but finishing it failed: %v", err)
		return false
	}
	if !confirmed {
		// Each operation that did not read back says why, in text mode too: an
		// approval key left in the Keychain is named with where to remove it.
		hooksMissing := false
		for _, r := range results {
			if r.Status != "missing" {
				continue
			}
			if activation.ApprovalOp(r.Op.Kind) && r.Detail != "" {
				a.errorf("%s", r.Detail)
				continue
			}
			hooksMissing = true
		}
		if hooksMissing {
			a.errorf("the administrator step ran, but OpenBox's hooks do not read back from the managed files; " +
				"run `openbox doctor`")
		}
		return false
	}
	for _, tool := range tools {
		a.row("hooks", "%s: %s in %s (administrator-owned)", tool, done, devconfig.ManagedHooksFileHere(tool).Path)
	}
	return true
}

// stepStatus is an administrator operation's outcome in the machine
// protocol's step vocabulary.
func stepStatus(status string) string {
	switch status {
	case "applied":
		return "done"
	case "skipped":
		return "skipped"
	}
	return "failed"
}

// hooksAdminStep adds the hooks plan to the step's fields and to the run's
// follow-ups, as adminStep does for the system proxy.
func (a *app) hooksAdminStep(fields map[string]any, plan activation.AdminPlanRef, verb string) {
	a.adminPlanFields(fields, plan)
	a.followUp("admin", "approve the "+verb+" of OpenBox's hooks in the administrator-owned settings", adminPlanNames(plan))
}

// removeManagedHooks takes OpenBox's entries out of every administrator-owned
// hooks file that carries them, through one administrator step. IT's entries
// stay. The caller has already confirmed the removal with the developer, out
// of band. It reports false when the removal did not happen.
func (a *app) removeManagedHooks() bool {
	var ops []activation.AdminOp
	var tools []string
	for _, tool := range devconfig.ManagedProviders() {
		mf := devconfig.ManagedHooksFileHere(tool)
		if !mf.HasLane() {
			continue
		}
		raw, err := os.ReadFile(mf.Path)
		if err != nil || !providers.ManagedHooksMentioned(tool, raw) {
			continue
		}
		ops = append(ops, activation.AdminOp{Kind: activation.ManagedHookOp(tool, true)})
		tools = append(tools, tool)
	}
	keyOps, err := approvalKeyRemoval()
	if err != nil {
		a.row("approvals", "the approval key could not be removed from this account: %v", err)
	}
	ops = append(ops, keyOps...)
	// The engine goes last: until then the hooks and the approval key's
	// administrator steps still run it.
	if engine := devconfig.AdminEnginePath(); engine != "" &&
		(adminEngineRemovalPending(engine) || runtime.GOOS == "darwin" && len(tools) != 0) {
		// The Desktop updater can repair a missing engine until the plan
		// takes the update lock. Include removal if managed hooks still exist.
		ops = append(ops, activation.AdminOp{Kind: activation.AdminOpRemoveEngine})
	}
	if len(ops) == 0 {
		return true
	}
	return a.runHooksPlan(activation.AdminPlan{Purpose: activation.AdminPurposeRemoveHooks, Ops: ops}, tools)
}

// managedUpToDate reports whether tool's managed file already holds OpenBox's
// complete install, every entry at the administrator-owned engine and in the
// form this version writes.
func managedUpToDate(tool string) bool {
	raw, err := os.ReadFile(devconfig.ManagedHooksFileHere(tool).Path)
	return err == nil && providers.ManagedHooksAt(tool, raw, devconfig.AdminEnginePath(), providers.ManagedHome(tool)) &&
		!providers.ManagedHooksOutdated(tool, raw)
}

// userHooksLeft reports OpenBox entries an older user-level install left in
// tool's own hook file.
func userHooksLeft(tool string) bool {
	path, err := providers.UserHooksPath(tool)
	if err != nil {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, m := range providers.HookMarkers(tool) {
		if strings.Contains(string(raw), m) {
			return true
		}
	}
	return false
}

// finalizeHooksPlan is the developer's close of a hooks plan: each managed
// file is read back, and an install confirmed for an agent removes that
// agent's user-level entries (the migration), so its hooks run once. A plan
// confirmed in full is deleted; otherwise it stays for a retry.
func finalizeHooksPlan(ap activation.AdminPlan) ([]activation.AdminOpResult, bool, error) {
	if ap.Purpose == activation.AdminPurposeUpdateEngine || ap.Purpose == activation.AdminPurposeRecoverEngine {
		source, err := desktopEngineExecutable()
		if err != nil {
			return nil, false, err
		}
		status, _ := inspectManagedEngine(source)
		if status.State != "current" {
			return nil, false, fmt.Errorf("protection could not be verified after the administrator step: %s", status.Message)
		}
	}

	confirmed := true
	var results []activation.AdminOpResult
	for _, op := range ap.Ops {
		if activation.ApprovalOp(op.Kind) {
			confirm := approvalOpConfirmed
			if engineOp(op.Kind) {
				confirm = engineOpConfirmed
			}
			ok, detail := confirm(op)
			status := "applied"
			if !ok {
				status, confirmed = "missing", false
			}
			results = append(results, activation.AdminOpResult{Op: op, Status: status, Detail: detail})
			continue
		}
		tool, remove, ok := activation.ManagedOpProvider(op.Kind)
		if !ok {
			return results, false, fmt.Errorf("%s is not a hooks operation", op.Kind)
		}
		mf := devconfig.ManagedHooksFileHere(tool)
		raw, err := os.ReadFile(mf.Path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return results, false, err
		}
		installed := providers.ManagedHooksAt(tool, raw, devconfig.AdminEnginePath(), op.Args["openbox_home"])
		if remove {
			installed = providers.ManagedHooksMentioned(tool, raw)
		}
		done := installed != remove
		if done && !remove {
			if err := removeUserHooks(tool); err != nil {
				results = append(results, activation.AdminOpResult{Op: op, Status: "applied",
					Detail: "installed; removing the older user-level entries failed: " + err.Error()})
				confirmed = false
				continue
			}
		}
		status := "applied"
		if !done {
			status, confirmed = "missing", false
		}
		results = append(results, activation.AdminOpResult{Op: op, Status: status})
	}
	if confirmed {
		if ap.Purpose == activation.AdminPurposeInstallHooks {
			if err := setuptransaction.MarkAdminHooksApplied(ap.ID); err != nil {
				return results, true, fmt.Errorf("record the administrator step in setup's recovery journal: %w", err)
			}
		}
		if err := os.Remove(ap.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return results, true, err
		}
	}
	return results, confirmed, nil
}

// removeUserHooks takes OpenBox's entries out of tool's own hook file. The
// other keys and the developer's own hooks stay.
func removeUserHooks(tool string) error {
	path, err := providers.UserHooksPath(tool)
	if err != nil {
		return err
	}
	_, err = providers.RemoveProviderHooks(tool, path)
	return err
}

// managedStandDown reports whether a hook run from a user-level entry should
// do nothing because tool's managed file now carries OpenBox's managed
// handlers: the managed one runs for the same event, so running this one too
// would check every call twice. A file that cannot be read never makes a
// hook stand down.
func managedStandDown(tool string) bool {
	mf := devconfig.ManagedHooksFileHere(tool)
	if !mf.HasLane() {
		return false
	}
	f, err := os.Open(mf.Path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, maxManagedFile)
	n, _ := f.Read(buf)
	return providers.ManagedHooksMentioned(tool, buf[:n])
}

// maxManagedFile bounds what the hook runtime and the elevated step read of
// a managed file.
const maxManagedFile = 1 << 20

// managedHookArg is the mark every adapter writes into a managed handler's
// command (claudecode, codex and muse each declare it as ManagedHookArg).
const managedHookArg = "--managed"

// engineOp reports the engine's own kinds among the hooks plan's
// administrator operations.
func engineOp(kind string) bool {
	return kind == activation.AdminOpInstallEngine || kind == activation.AdminOpRemoveEngine
}

// applyEngineOp is the elevated half of install_engine or remove_engine.
func applyEngineOp(op activation.AdminOp, ap activation.AdminPlan) (status, detail string, err error) {
	if op.Kind == activation.AdminOpRemoveEngine {
		status, detail, err = removeAdminEngine()
	} else {
		status, detail, err = installAdminEngine(op.Args["source"], ap)
		if err == nil {
			// Without the service, updates ask for approval each time.
			if err := installCheckService(); err != nil {
				detail += fmt.Sprintf(" (automatic updates are off: %v)", err)
			}
		}
	}
	if err != nil {
		return "failed", err.Error(), err
	}
	return status, detail, nil
}

// applyHooksPlan is the elevated half of a hooks plan. It copies the engine
// into the administrator-owned location (install_engine), then for each
// agent checks that engine on disk, reads the managed file (refusing one that
// is a link or not administrator-owned), merges or removes OpenBox's entries
// with the adapter's own code, at that engine, writes the file back
// atomically and reads it back. It writes nothing under any home directory.
func applyHooksPlan(ap activation.AdminPlan, report func(activation.AdminOpResult)) error {
	if runtime.GOOS == "darwin" && ap.Purpose == activation.AdminPurposeRemoveHooks && len(ap.Ops) != 0 {
		engineIndex := slices.IndexFunc(ap.Ops, func(op activation.AdminOp) bool {
			return op.Kind == activation.AdminOpRemoveEngine
		})
		// Keep protection intact if an updater owns the lock. Even the
		// earlier hook and approval-key operations must wait for a retry.
		unlock, err := lockMacDesktopEngineRemoval(engineIndex >= 0)
		if err != nil {
			op := ap.Ops[max(engineIndex, 0)]
			report(activation.AdminOpResult{Op: op, Status: "failed", Detail: err.Error()})
			return fmt.Errorf("%s: %w", op.Kind, err)
		}
		defer unlock()
	}
	for _, op := range ap.Ops {
		if activation.ApprovalOp(op.Kind) {
			apply := applyApprovalOp
			if engineOp(op.Kind) {
				apply = applyEngineOp
			} else if err := prepareApprovalOp(op); err != nil {
				report(activation.AdminOpResult{Op: op, Status: "failed", Detail: err.Error()})
				return fmt.Errorf("%s: %w", op.Kind, err)
			}
			status, detail, err := apply(op, ap)
			report(activation.AdminOpResult{Op: op, Status: status, Detail: detail})
			if err != nil {
				return fmt.Errorf("%s: %w", op.Kind, err)
			}
			continue
		}
		tool, remove, ok := activation.ManagedOpProvider(op.Kind)
		if !ok {
			return fmt.Errorf("%s is not a hooks operation", op.Kind)
		}
		mf := devconfig.ManagedHooksFileHere(tool)
		if !mf.HasLane() {
			report(activation.AdminOpResult{Op: op, Status: "failed", Detail: mf.NoLaneReason})
			return fmt.Errorf("%s has no administrator-owned hooks location on this system", tool)
		}
		fail := func(err error) error {
			report(activation.AdminOpResult{Op: op, Status: "failed", Detail: err.Error()})
			return fmt.Errorf("%s: %w", op.Kind, err)
		}
		before, existed, err := readManagedFile(mf.Path)
		if err != nil {
			return fail(err)
		}
		var out []byte
		if remove {
			var had bool
			if out, had, err = providers.RemoveManagedHooks(tool, before); err != nil {
				return fail(err)
			}
			if !had {
				report(activation.AdminOpResult{Op: op, Status: "skipped", Detail: "no OpenBox hooks in " + mf.Path})
				continue
			}
		} else {
			if err := checkAdminEngine(); err != nil {
				return fail(err)
			}
			if out, err = providers.MergeManagedHooks(tool, before, devconfig.AdminEnginePath(), op.Args["openbox_home"]); err != nil {
				return fail(err)
			}
		}
		if existed && string(out) == string(before) {
			report(activation.AdminOpResult{Op: op, Status: "skipped", Detail: "already as it should be"})
			continue
		}
		if err := writeManagedFile(mf.Path, out); err != nil {
			return fail(err)
		}
		back, _, err := readManagedFile(mf.Path)
		if err != nil {
			return fail(err)
		}
		installed := providers.ManagedHooksAt(tool, back, devconfig.AdminEnginePath(), op.Args["openbox_home"])
		if remove {
			installed = providers.ManagedHooksMentioned(tool, back)
		}
		if installed == remove {
			return fail(fmt.Errorf("%s did not read back as written", mf.Path))
		}
		report(activation.AdminOpResult{Op: op, Status: "applied", Detail: mf.Path})
	}
	return nil
}
