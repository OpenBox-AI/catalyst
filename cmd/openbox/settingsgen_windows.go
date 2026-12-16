//go:build windows

package main

import "github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"

// platformSealGenerations is the approval service on Windows; when the key is
// held locally (a test) they stay in the test home (the fallback).
func platformSealGenerations() weakening.Store {
	if keyHeldLocally() {
		return nil
	}
	return serviceGenerations{exchange: callApprovalService}
}
