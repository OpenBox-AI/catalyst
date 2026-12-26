package main

import (
	"errors"
	"fmt"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

// ensureEnrollmentAuthority runs before credential exchange. Desktop prepares
// the key in a separate transaction step so macOS can raise its own prompt.
// Never treat a pending administrator plan as permission to sign in.
func (a *app) ensureEnrollmentAuthority() error {
	if a.desktopSetup == nil {
		ops, err := approvalKeyInstallOps(devconfig.AdminEnginePath())
		if err != nil {
			return err
		}
		if len(ops) > 0 {
			source, err := engineSourceWithCompanions()
			if err != nil {
				return err
			}
			engine, err := engineInstallOps(source)
			if err != nil {
				return err
			}
			if !a.runHooksPlan(activation.AdminPlan{Purpose: activation.AdminPurposeInstallHooks, Ops: append(engine, ops...)}, nil) || a.adminPending {
				return errors.New("administrator approval is required before organization sign-in")
			}
		}
	}
	if err := approvalKeyReady(); err != nil {
		return fmt.Errorf("the organization signing key is unavailable: %w", err)
	}
	return nil
}
