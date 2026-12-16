//go:build windows

package main

import (
	"fmt"
	"os"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"golang.org/x/sys/windows"
)

// Elevate only the signed, administrator-owned cleanup CLI. The process
// requesting the subsequent consent window stays in the desktop user's session.
func platformUninstallApprovalRepair() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := verifyDesktopEngineSource(exe); err != nil {
		return fmt.Errorf("cannot use this uninstaller to repair %s: %w", approvalServiceName, err)
	}
	result := runElevated(exe, "admin-apply --"+uninstallApprovalRepair)
	switch result.outcome {
	case "ok":
		return nil
	case "cancelled":
		return fmt.Errorf("administrator approval to repair %s was declined: %w", approvalServiceName, errNotConfirmed)
	case "failed":
		return fmt.Errorf("repairing %s failed (%s). Check the Windows Application event log for %s and retry", approvalServiceName, result.detail, approvalServiceName)
	default:
		return fmt.Errorf("could not run the administrator repair for %s: %s", approvalServiceName, result.detail)
	}
}

func (a *app) applyUninstallApprovalRepair() int {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return a.errorf("the uninstall approval repair requires administrator privileges")
	}
	if err := repairUninstallApprovalService(); err != nil {
		approvalServiceLog(err)
		return a.errorf("prepare uninstall approval: %v", err)
	}
	return exitOK
}

func repairUninstallApprovalService() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := verifyDesktopEngineSource(exe); err != nil {
		return err
	}
	st, err := queryApprovalService()
	if err != nil {
		return err
	}
	engine := devconfig.AdminEnginePath()
	if err := st.checkUninstallRepair(engine); err != nil {
		return err
	}
	ops, err := uninstallApprovalRepairOps(exe, checkAdminEngine())
	if err != nil {
		return err
	}
	// Reuse the install's protected directories, engine signature checks, and
	// service startup/readiness wait. No hook or removal operation is included.
	return applyHooksPlan(activation.AdminPlan{Purpose: uninstallApprovalRepair, Ops: ops}, func(activation.AdminOpResult) {})
}

func (s approvalServiceState) checkUninstallRepair(engine string) error {
	if s.exists && (!s.usesEngine(engine) || s.cfg.ServiceType != windows.SERVICE_WIN32_OWN_PROCESS) {
		return fmt.Errorf("the existing %s service has an unexpected executable, account or service type", approvalServiceName)
	}
	return nil
}
