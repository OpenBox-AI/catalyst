package main

import (
	"slices"
)

// approvalLimits are what an approval on this machine can and cannot
// withstand, for doctor: stated per system, so a reader knows which
// approvals an agent set on misbehaving could still forge here.
func approvalLimits(goos string, tools []string, uacWeak bool) []string {
	var lines []string
	switch goos {
	case "darwin":
		lines = []string{"lasting approvals (allow always, acknowledgements, continue answers) and every command that lowers protection " +
			"(safety and config changes, safety reports, checks wrong, loosened rules, removed session protection, pause, uninstall, a standalone re-install) " +
			"take effect only after you confirm them in the macOS prompt (Touch ID or your password), which the agent cannot answer"}
	case "windows":
		lines = []string{"lasting approvals (allow always, acknowledgements, continue answers) and every command that lowers protection " +
			"(safety and config changes, safety reports, checks wrong, loosened rules, removed session protection, pause, uninstall, a standalone re-install) " +
			"take effect only after you confirm them in the OpenBox window on the secure desktop, which the agent cannot answer; " +
			"a lasting record is signed in that window, for exactly what it showed"}
	default:
		lines = []string{"this system has no protected key store and no system prompt: approvals here are no stronger than the files in your home, " +
			"and a command that lowers protection is gated only by its refusal inside an agent session (and, for uninstall and init, a terminal question)"}
	}
	lines = append(lines, "one-time approvals (allow S-n once, a drift once answer) are typed replies, which an agent set on misbehaving can forge by driving its own tool")
	if goos == "windows" && uacWeak {
		lines = append(lines, "this account is an administrator and UAC is not set to Always notify, so a program can raise itself without a prompt: the approval service and its window do not hold against the agent here; use a standard account or set UAC to Always notify")
	}
	if goos == "darwin" && slices.Contains(tools, "muse") {
		lines = append(lines, "Muse keeps its OpenBox hook in your own settings on macOS, so an agent can remove it")
	}
	return lines
}

// reportApprovalLimits prints approvalLimits for this machine.
func (a *app) reportApprovalLimits() {
	for _, l := range approvalLimits(lmsGOOS, installedTools(), uacLetsProgramsRaiseThemselves()) {
		a.wrapRow("approvals", "%s", l)
	}
}
