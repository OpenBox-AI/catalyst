package main

import (
	"strings"
	"testing"
)

// doctor states, per system, which approvals an agent could still forge.
func TestApprovalLimitsSayWhatHoldsOnEachSystem(t *testing.T) {
	has := func(lines []string, s string) bool {
		for _, l := range lines {
			if strings.Contains(l, s) {
				return true
			}
		}
		return false
	}
	mac := approvalLimits("darwin", []string{"claude-code", "muse"}, false, true)
	if !has(mac, "Touch ID") || !has(mac, "can forge") || !has(mac, "Muse keeps its OpenBox hook") {
		t.Fatalf("macOS: %q", mac)
	}
	if has(approvalLimits("darwin", []string{"claude-code"}, false, true), "Muse") {
		t.Fatal("the Muse note without Muse")
	}
	win := approvalLimits("windows", nil, true, true)
	if !has(win, "secure desktop") || !has(win, "Always notify") || !has(win, "can forge") {
		t.Fatalf("Windows, weak UAC: %q", win)
	}
	if has(approvalLimits("windows", nil, false, true), "Always notify") {
		t.Fatal("the UAC warning on a standard account")
	}
	// A Mac without the helper says so, and claims no prompt.
	if bare := approvalLimits("darwin", []string{"muse"}, false, false); !has(bare, "no system confirmation prompt") || !has(bare, "can forge") ||
		has(bare, "Touch ID") || !has(bare, "Muse keeps its OpenBox hook") {
		t.Fatalf("macOS without the prompt: %q", bare)
	}
	if lin := approvalLimits("linux", nil, false, true); !has(lin, "no protected key store") || !has(lin, "can forge") {
		t.Fatalf("Linux: %q", lin)
	}
}
