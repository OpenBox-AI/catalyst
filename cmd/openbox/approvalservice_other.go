//go:build !windows

package main

import "context"

// runApprovalService is the Windows approval service's entry point; no other
// system has one.
func (a *app) runApprovalService([]string) int {
	return a.errorf("the approval service runs on Windows only")
}

// runApprovalConsent is the Windows consent window; no other system has one.
func (a *app) runApprovalConsent([]string) int {
	return a.errorf("approval-consent runs on Windows only")
}

// serviceConsent is the Windows approval service's consent window.
func serviceConsent(string) error { return errNoOutOfBandConfirm }

func platformUninstallApprovalRepair() error { return errNoOutOfBandConfirm }

func (a *app) applyUninstallApprovalRepair() int          { return exitUsage }
func serviceConsentForHook(context.Context, string) error { return errNoOutOfBandConfirm }
