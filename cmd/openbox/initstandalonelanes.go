package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/gatewayservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// stopGatewayLane is the part of a switch to standalone that takes the tool
// off the one lane that only exists to talk to an OpenBox server: the
// gateway (Claude Code's base-URL relay). It runs after the tool's dev.json
// says standalone.
//
// Telemetry and the transport relay are not server lanes. Both stay, with
// every tool's pointers at them: for a standalone tool each records (and the
// relay gates) on this machine and sends nothing to a server. Every lane a
// provider supports is set up in either mode; only the relay is opt-in.
//
// The gateway is one daemon per machine, shared by every Claude Code
// install, while the mode is per tool. So the switching tool's own gateway
// pointer always comes out, and the daemon comes down only when no installed
// tool is still a cloud install. Running it again finds nothing to do.
//
// It reports false when something it had to remove is still in place.
func (a *app) stopGatewayLane(tool string) bool {
	home := a.homeDir()
	if home == "" || !filepath.IsAbs(home) {
		a.row("server lanes", "NOT CHECKED: HOME is %q, not an absolute path, so the lane units and "+
			"settings cannot be found. Set HOME and run init again", home)
		return false
	}
	// OPENBOX_MODE or a locked managed mode outranks the dev.json just
	// written. A tool they keep in cloud mode is still governed, and its
	// lanes stay with it.
	if !toolStandalone(tool) {
		a.row("server lanes", "kept: %s still resolves to cloud mode, because %s or a locked mode in the "+
			"managed config (%s) outranks dev.json", tool, devconfig.EnvMode, devconfig.ManagedConfigPath())
		return true
	}
	if cloud := cloudTools(); len(cloud) > 0 {
		if provider.Name(tool) == provider.ClaudeCode {
			if err := a.deactivateGateway(home); err != nil {
				fmt.Fprintf(a.stderr, "warning: could not take Claude Code off the gateway: %v\n", err)
				a.row("server lanes", "NOT DETACHED for %s; see the warning above, then run init again", tool)
				return false
			}
		}
		a.row("server lanes", "gateway kept: still used by the cloud install of %s; %s no longer uses it",
			strings.Join(cloud, ", "), tool)
		return true
	}
	if !gatewayPresent(home) {
		a.row("server lanes", "none installed")
		return true
	}
	if res := a.runRemovals(home, removalRequest{gateway: true, keepTransport: true}); !res.ok() {
		a.row("server lanes", "NOT ALL REMOVED; see the warnings above, resolve them, then run init again")
		return false
	}
	a.row("server lanes", "removed gateway")
	return true
}

// cloudTools names the installed tools (a dev.json exists) that do not
// resolve to standalone. A dev.json whose mode cannot be read counts as cloud:
// keeping a daemon a registered tool needs is the safer error.
func cloudTools() []string {
	var out []string
	for _, tool := range provider.Supported() {
		p, err := devconfig.DevConfigPathFor(tool)
		if err != nil || !fileExists(p) {
			continue
		}
		if mode, err := devconfig.ResolveModeFor(tool); err != nil || mode != devconfig.ModeStandalone {
			out = append(out, tool)
		}
	}
	return out
}

// gatewayPresent reports whether anything of the gateway is on this machine:
// its unit file or Claude Code's base-URL key routed at it.
func gatewayPresent(home string) bool {
	if laneInstalled(laneservice.Gateway("", "", "", false), home) {
		return true
	}
	_, present := gatewayservice.CurrentEnv(home)
	return present
}

// setupStandaloneLanes installs (or re-proves) every model-call lane a
// standalone tool supports, the same way a cloud install does: telemetry
// always, and the relay where it has a transport arm (a system PAC to route
// it, and the developer's agreement). Both record on this machine for a
// standalone tool. It runs after stopGatewayLane. It reports false when a
// lane that was wanted did not come up.
func (a *app) setupStandaloneLanes(tool string) bool {
	transportArm := a.installTransportArm(provider.Name(tool))
	if transportArm {
		if err := a.reissueLegacyCAIfNeeded(); err != nil {
			fmt.Fprintf(a.stderr, "warning: could not re-issue the legacy CA: %v\n", err)
		}
	}
	report := a.setupLanes(laneRequest{
		telemetry:     true,
		transport:     transportArm,
		telemetryAddr: telemetry.DefaultAddr,
		transportAddr: transport.DefaultAddr,
		provider:      tool,
	})
	report.local = true
	report.print(a)
	if transportArm {
		a.note("For every standalone tool the relay records on this machine whatever reaches it",
			"through the system proxy: model calls of a tool that follows it, Codex replies",
			"on chatgpt.com, and claude.ai chats in the desktop app and browsers. A claude.ai",
			"chat's prompt is checked before it is sent; the tools' own prompts are checked",
			"by their hooks.")
	}
	return len(report.failed) == 0
}
