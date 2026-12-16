//go:build !darwin

package main

import (
	"errors"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

func desktopApprovalRecoveryPending() (bool, error) { return false, nil }

func eligibleDesktopApprovalRecovery(string) error {
	return errors.New("this system does not use an approval pin")
}

func applyDesktopApprovalRecovery(activation.AdminPlan, string, string, func(activation.AdminOpResult)) error {
	return errors.New("this system does not use an approval pin")
}
