//go:build !darwin

package main

import (
	"context"
	"errors"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

func managedRelayInstalled() bool                              { return false }
func orphanRelayEntry(string) (*activation.SystemEntry, error) { return nil, nil }
func cleanupLegacyRelay(context.Context, activation.AdminPlan) error {
	return errors.New("protected Relay cleanup requires macOS")
}

func legacyRelayFilesPresent(string) bool { return false }
