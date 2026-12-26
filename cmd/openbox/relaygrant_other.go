//go:build !darwin

package main

import (
	"context"
	"errors"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

func applyProtectedRelay(activation.AdminPlan, *activation.SystemEntry, func(activation.AdminOpResult)) error {
	return errors.New("protected relay requires macOS")
}

func runRelayProcess(string) int { return exitError }

func checkUserRelayTrust(context.Context) error { return nil }
func requireRelayDetached() error               { return nil }
