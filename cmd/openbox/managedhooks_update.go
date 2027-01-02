package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
)

// desktopEngineExecutable is the app's current engine, with a seam for the
// isolated administrator update tests.
var desktopEngineExecutable = os.Executable

// An empty error and false means no provider has OpenBox-owned managed hooks.
// The adapters parse the actual handler paths rather than inferring them from
// provider selection or from the expected installation location.
func managedEngineInUse() (bool, error) {
	found := false
	for _, tool := range devconfig.ManagedProviders() {
		mf := devconfig.ManagedHooksFileHere(tool)
		if !mf.HasLane() {
			found = found || providers.UserHooksAtAdminEngine(tool)
			continue
		}
		paths := []string{mf.Path}
		if tool == "claude-code" {
			paths = append(paths, managedDropIns()...)
		}
		for _, path := range paths {
			used, err := inspectManagedEngineTarget(tool, path)
			if err != nil {
				return false, err
			}
			found = found || used
		}
	}
	return found, nil
}

func inspectManagedEngineTarget(tool, path string) (bool, error) {
	raw, exists, err := readManagedFile(path)
	if err != nil {
		return false, fmt.Errorf("could not inspect %s: %w", path, err)
	}
	if !exists || len(raw) == 0 {
		return false, nil
	}
	engine, home := devconfig.AdminEnginePath(), providers.ManagedHome(tool)
	// Use the adapter's existing validation without applying its proposed edit.
	if _, err := providers.MergeManagedHooks(tool, raw, engine, home); err != nil {
		return false, fmt.Errorf("could not interpret %s: %w", path, err)
	}
	engines := providers.ManagedHookEngines(tool, raw)
	if len(engines) == 0 && !providers.ManagedHooksMentioned(tool, raw) {
		return false, nil
	}
	if len(engines) == 0 {
		return false, fmt.Errorf("could not resolve the engine used by the OpenBox hooks in %s", path)
	}
	for _, actual := range engines {
		if actual != engine {
			return false, fmt.Errorf("an OpenBox hook in %s uses an unexpected engine: %s", path, actual)
		}
	}
	return true, nil
}

type managedEngineStatus struct {
	RecoveryImpact string                   `json:"recovery_impact,omitempty"`
	State          string                   `json:"state"`
	Message        string                   `json:"message,omitempty"`
	Components     []managedEngineComponent `json:"components,omitempty"`
}

type managedEngineComponent struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

func installedEngineComponentState(dst, expectedDigest string) string {
	actual, err := installedEngineDigest(dst)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "missing"
	case err != nil:
		return "unverified"
	case actual != expectedDigest:
		return "stale"
	default:
		return "current"
	}
}

func inspectManagedEngine(source string) (managedEngineStatus, []activation.AdminOp) {
	var components []managedEngineComponent
	blocked := func(err error) (managedEngineStatus, []activation.AdminOp) {
		return managedEngineStatus{State: "blocked", Message: err.Error(), Components: components}, nil
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		return managedEngineStatus{State: "unmanaged"}, nil
	}
	used, err := managedEngineInUse()
	if err != nil {
		components = append(components, managedEngineComponent{"Managed hook targets", "unverified"})
		return blocked(err)
	}
	if !used {
		return managedEngineStatus{State: "unmanaged"}, nil
	}
	components = append(components, managedEngineComponent{"Managed hook targets", "current"})
	if err := verifyDesktopEngineSource(source); err != nil {
		components = append(components, managedEngineComponent{"Packaged CLI", "unverified"})
		return blocked(err)
	}
	items := engineItems(source)
	if !completeDesktopEngineItems(items) {
		components = append(components, managedEngineComponent{"Packaged protection companions", "missing"})
		return blocked(errors.New("the Desktop package is missing a required protection companion"))
	}
	adminEngineErr := checkAdminEngine()
	for _, item := range items {
		name := filepath.Base(item.dst)
		digest, err := checkedEngineSourceDigest(item, nilEngineCheck)
		if err != nil {
			components = append(components, managedEngineComponent{"Packaged " + name, "unverified"})
			return blocked(fmt.Errorf("could not verify the packaged protection files: %w", err))
		}
		if err := verifyPackagedCompanion(item); err != nil {
			components = append(components, managedEngineComponent{"Packaged " + name, "unverified"})
			return blocked(fmt.Errorf("could not verify the packaged protection companion %s: %w", name, err))
		}
		componentState := "unverified"
		if adminEngineErr == nil || errors.Is(adminEngineErr, os.ErrNotExist) {
			componentState = installedEngineComponentState(item.dst, digest)
		}
		components = append(components, managedEngineComponent{name, componentState})
	}
	if adminEngineErr != nil && !errors.Is(adminEngineErr, os.ErrNotExist) {
		return blocked(adminEngineErr)
	}
	_, interrupted, err := readManagedFile(desktopEngineUpdateMarker())
	if err != nil {
		return blocked(err)
	}
	ops, err := engineInstallOps(source)
	if err != nil {
		return blocked(err)
	}
	// Identical bytes with an invalid or interrupted development pin still
	// require the administrator step to re-establish trust.
	if len(ops) == 0 && (interrupted || verifyEngineCopy(devconfig.AdminEnginePath()) != nil) {
		ops = []activation.AdminOp{{Kind: activation.AdminOpInstallEngine, Args: map[string]string{"source": source}}}
	}
	if len(ops) != 0 {
		if err := checkDesktopEngineDowngrade(); err != nil {
			return blocked(err)
		}
	}
	keyOps, err := desktopApprovalUpdateOps(source)
	recoveryPending, recoveryErr := desktopApprovalRecoveryPending()
	if recoveryErr != nil {
		return blocked(recoveryErr)
	}
	if recoveryPending || errors.Is(err, errDesktopApprovalMismatch) {
		if eligible := eligibleDesktopApprovalRecovery(source); eligible != nil {
			components = append(components, managedEngineComponent{"Approval continuity", "unverified"})
			return blocked(eligible)
		}
		if err := checkDesktopEngineDowngrade(); err != nil {
			return blocked(err)
		}
		components = append(components, managedEngineComponent{"Approval continuity", "unverified"})
		return managedEngineStatus{
			State:          "recovery",
			Message:        "The approval key needs to be replaced before this version can protect your coding agents.",
			RecoveryImpact: "Compatible engines transfer verified rule modes and timing. Previous action approvals, policy exceptions, and other settings lowerings need approval again. macOS will ask an administrator to approve recovery.",
			Components:     components,
		}, []activation.AdminOp{
			{Kind: activation.AdminOpInstallEngine, Args: map[string]string{"source": source}},
			{Kind: activation.AdminOpWriteApprovalPin},
		}
	}
	if err != nil {
		components = append(components, managedEngineComponent{"Approval continuity", "unverified"})
		return blocked(err)
	}
	windowsApprovalRepair := runtime.GOOS == "windows" && (len(keyOps) != 0 || interrupted)
	if windowsApprovalRepair {
		components = append(components, managedEngineComponent{"Approval service", "unverified"})
	}
	engineChanged := len(ops) != 0
	if runtime.GOOS == "windows" && engineChanged && len(keyOps) == 0 {
		keyOps = []activation.AdminOp{{Kind: activation.AdminOpInstallApprovalService}}
	}
	ops = append(ops, keyOps...)
	if len(ops) == 0 {
		for _, component := range components {
			if component.State != "current" {
				return blocked(errors.New("the protected files changed during verification. Check again before updating protection"))
			}
		}
		return managedEngineStatus{State: "current", Components: components}, nil
	}
	state := "available"
	message := "Administrator approval is required to update the engine used by your managed hooks."
	if checkServiceAvailable() && !checkServiceInstalled() {
		message = "Approve this update with your Mac password. Later updates to Catalyst’s checks install by themselves."
	}
	if windowsApprovalRepair {
		return managedEngineStatus{
			State:          "recovery",
			Message:        "The OpenBox approval service needs to be repaired.",
			RecoveryImpact: "Windows will ask an administrator to repair the approval service. If the stored signing key is missing, decisions signed with it will need approval again.",
			Components:     components,
		}, ops
	}
	if interrupted || checkAdminEngine() != nil || verifyEngineCopy(devconfig.AdminEnginePath()) != nil || !engineChanged {
		state = "recovery"
		message = "The managed protection engine or its approval components could not be verified. Update Protection to try again."
	}
	return managedEngineStatus{State: state, Message: message, Components: components}, ops
}

// Read-only counterpart to the elevated downgrade check. It does not consume
// the administrator's one-use exception. The elevated installer checks again.
func checkDesktopEngineDowngrade() error {
	dest := devconfig.AdminEnginePath()
	if checkAdminEngine() != nil || verifyEngineCopy(dest) != nil {
		return nil
	}
	scratch, err := os.MkdirTemp("", "openbox-engine-version-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	installed, err := probeEngineVersion(dest, activation.AdminPlan{}, scratch)
	if errors.Is(err, errEngineVersionUnknown) {
		return nil
	}
	if err != nil {
		return err
	}
	info := currentVersionInfo()
	next, valid := engineVersionOf(info.Version, info.BuildChannel)
	if valid && !next.olderThan(installed) {
		return nil
	}
	if valid {
		allowed, ok, err := readManagedFile(devconfig.AdminEngineDowngradeFlagPath())
		if err != nil {
			return err
		}
		if ok && strings.TrimSpace(string(allowed)) == next.raw {
			return nil
		}
	}
	return fmt.Errorf("the installed protection engine (%s) is newer than this app can install. Open a newer OpenBox app", installed.raw)
}

var errDesktopApprovalMismatch = errors.New("this app does not match the existing approval key's signing requirement")

func nilEngineCheck(*os.File, os.FileInfo) error { return nil }

func (a *app) desktopManagedEngine(update bool) int {
	return a.desktopManagedEngineAction(update, false)
}

func (a *app) desktopManagedEngineAction(update, recover bool) int {
	if update || recover {
		if code, stop := a.refuseInAgentSession("openbox setup"); stop {
			return code
		}
	}
	source, err := desktopEngineExecutable()
	if err != nil {
		return a.errorf("%v", err)
	}
	status, ops := inspectManagedEngine(source)
	if len(ops) == 0 || (status.RecoveryImpact == "" && !update) || (status.RecoveryImpact != "" && !recover) {
		return a.printDocument(map[string]any{"event": "result", "ok": true, "managed_engine": status})
	}
	if pending, err := setupPending(); err != nil || pending["recovery_required"] == true {
		return a.errorf("finish recovering setup before updating protection")
	}
	purpose := activation.AdminPurposeUpdateEngine
	if recover && runtime.GOOS == "darwin" {
		purpose = activation.AdminPurposeRecoverEngine
	}
	plan, err := activation.WriteAdminPlan(a.homeDir(), activation.AdminPlan{
		Purpose: purpose, Ops: ops,
	})
	if err != nil {
		return a.errorf("could not prepare the protection update: %v", err)
	}
	outcome, detail := elevateFn(a, plan.Ref())
	switch outcome {
	case elevationNeedsApp:
		return a.printDocument(map[string]any{"event": "result", "ok": true, "plan_path": plan.Path})
	case elevationApplied:
		_, confirmed, err := finalizeHooksPlan(plan)
		if err != nil || !confirmed {
			return a.errorf("administrator approval completed, but the engine update could not be verified")
		}
	case elevationDeclined, elevationNotAdmin:
		_ = os.Remove(plan.Path)
		return a.printDocument(map[string]any{"event": "result", "ok": true, "declined": true})
	default:
		_ = os.Remove(plan.Path)
		return a.errorf("the administrator step did not complete: %s", detail)
	}
	return a.printDocument(map[string]any{"event": "result", "ok": true})
}

// Re-check the managed entries after consent and bind the installed executable
// to the trusted process that the native administrator flow launched.
func applyDesktopEngineUpdate(ap activation.AdminPlan, pin, bundleSource string, report func(activation.AdminOpResult)) error {
	used, err := managedEngineInUse()
	if err != nil {
		return err
	}
	if !used {
		return errors.New("there are no OpenBox managed hooks to update")
	}
	for _, op := range ap.Ops {
		if op.Kind != activation.AdminOpInstallEngine &&
			(runtime.GOOS != "windows" || op.Kind != activation.AdminOpInstallApprovalService) {
			return fmt.Errorf("a protection update cannot apply %s on this system", op.Kind)
		}
	}
	staged, err := desktopEngineExecutable()
	if err != nil {
		return err
	}
	if bundleSource == "" {
		bundleSource = staged
	}
	verify, commitPin, err := desktopEngineVerifier(staged, pin)
	if err != nil {
		return err
	}
	unlock, err := lockDesktopEngineUpdate()
	if err != nil {
		return err
	}
	defer unlock()
	if pending, err := desktopApprovalRecoveryPending(); err != nil || pending {
		return errors.Join(errors.New("finish the pending approval recovery before updating protection"), err)
	}
	var engine, service *activation.AdminOp
	for i := range ap.Ops {
		op := &ap.Ops[i]
		if op.Kind == activation.AdminOpInstallEngine {
			engine = op
		} else {
			service = op
		}
	}
	var restoreService func() error
	if service != nil {
		var err error
		restoreService, err = restoreDesktopApprovalService()
		if err != nil {
			return fmt.Errorf("could not preserve the previous OpenBox approval service: %w", err)
		}
	}
	touchedService := false
	applyService := func() error {
		if service == nil {
			return nil
		}
		if err := verify(devconfig.AdminEnginePath()); err != nil {
			return fmt.Errorf("could not verify the engine for the approval service: %w", err)
		}
		touchedService = true
		approval := ap
		approval.Ops = []activation.AdminOp{*service}
		if err := applyHooksPlan(approval, report); err != nil {
			return err
		}
		operations, err := desktopApprovalUpdateOps(staged)
		if err != nil || len(operations) != 0 {
			return errors.Join(errors.New("could not verify the active OpenBox approval service"), err)
		}
		return nil
	}
	rollbackService := func(failure error) error {
		if touchedService && restoreService != nil {
			return errors.Join(failure, restoreService())
		}
		return failure
	}
	if engine == nil {
		if err := writeManagedFile(desktopEngineUpdateMarker(), []byte("pending\n")); err != nil {
			return err
		}
		if err := applyService(); err != nil {
			return rollbackService(err)
		}
		return finishDesktopEngineUpdate()
	}
	if filepath.Clean(engine.Args["source"]) != filepath.Clean(bundleSource) {
		return errors.New("the requested source differs from the approved Desktop package")
	}
	status, detail, err := installDesktopEngineFiles(bundleSource, ap, verify, func() error {
		if err := commitPin(); err != nil {
			return err
		}
		return applyService()
	})
	if err != nil {
		err = rollbackService(err)
		if touchedService {
			// A successful file rollback clears its marker. Keep a retry
			// visible after any failed approval-service operation.
			err = errors.Join(err, writeManagedFile(desktopEngineUpdateMarker(), []byte("pending\n")))
		}
		report(activation.AdminOpResult{Op: *engine, Status: "failed", Detail: err.Error()})
		return err
	}
	// The checks are updated either way. Without the service the next update
	// asks for approval, as this one did.
	if err := installCheckService(); err != nil {
		detail += fmt.Sprintf(" (automatic updates are off: %v)", err)
	}
	report(activation.AdminOpResult{Op: *engine, Status: status, Detail: detail})
	return finishDesktopEngineUpdate()
}

func desktopCandidateVerifier(staged string, signature func(string) error) func(string) error {
	return func(candidate string) error {
		same, err := sameEngineTree(staged, candidate)
		if err != nil {
			return err
		}
		if !same {
			return errors.New("the engine to install differs from the administrator-approved Desktop executable")
		}
		return signature(candidate)
	}
}
