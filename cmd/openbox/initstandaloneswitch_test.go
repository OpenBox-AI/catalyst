package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/gatewayservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// serverLaneUnits names the unit file of each lane that talks to an OpenBox
// server, under the developer's home.
func serverLaneUnits(home string) map[string]string {
	return map[string]string{
		"gateway":   gatewayservice.UnitPath(runtime.GOOS, home),
		"telemetry": laneservice.Telemetry(telemetry.DefaultAddr, "", false).UnitPath(runtime.GOOS, home),
		"transport": laneservice.Transport(transport.DefaultAddr, "", false).UnitPath(runtime.GOOS, home),
	}
}

// cloudInstall runs a registered `init --provider <tool>` for each tool on the
// isolated home, then adds a gateway unit and its base URL the way an older
// binary left them: no current command installs a gateway, and a machine that
// still has one is exactly the one a switch must clean up.
func cloudInstall(t *testing.T, tools ...string) string {
	t.Helper()
	home := os.Getenv("HOME")
	seedCredentials(t, tools...)
	for _, tool := range tools {
		a, _, errb := testApp(nil)
		a.newRefresh = panicRefresh
		if code := a.run([]string{"init", "--provider", tool}); code != exitOK {
			t.Fatalf("cloud init --provider %s exit = %d; stderr=%q", tool, code, errb.String())
		}
	}
	if _, err := gatewayservice.WriteEnv(home, "127.0.0.1:18788"); err != nil {
		t.Fatalf("seed the gateway env key: %v", err)
	}
	if _, err := gatewayservice.WriteUnit(runtime.GOOS, home, "/usr/local/bin/openbox",
		"127.0.0.1:18788", "https://api.anthropic.com", false); err != nil {
		t.Fatalf("seed the gateway unit: %v", err)
	}
	// Codex's transport arm is the system PAC, so where the platform has none
	// (Linux) a Codex-only install has no transport unit to switch away from.
	transportArm := false
	for _, tool := range tools {
		transportArm = transportArm || hasTransportArm(provider.Name(tool))
	}
	for lane, unit := range serverLaneUnits(home) {
		if lane == "transport" && !transportArm {
			continue
		}
		if !fileExists(unit) {
			t.Fatalf("the cloud fixture has no %s unit at %s", lane, unit)
		}
	}
	return home
}

func TestInitStandaloneOverACloudInstallRemovesOnlyTheGateway(t *testing.T) {
	skipUnlessSupervised(t)
	isolateStandaloneHome(t)
	home := cloudInstall(t, "claude-code")
	if len(activation.ResolveElection(claudeSettingsPath(home)).Routed) == 0 {
		t.Fatal("the cloud fixture routed no lane through Claude Code's settings")
	}

	out := initStandalone(t, "claude-code")

	// Telemetry and the relay stay: in standalone they record on this
	// machine. Only the gateway exists just to talk to a server.
	units := serverLaneUnits(home)
	if fileExists(units["gateway"]) {
		t.Errorf("the gateway unit survived the switch to standalone: %s", units["gateway"])
	}
	if !fileExists(units["telemetry"]) {
		t.Errorf("the switch to standalone removed the telemetry lane: %s", units["telemetry"])
	}
	if hasTransportArm(provider.ClaudeCode) && !fileExists(units["transport"]) {
		t.Errorf("the switch to standalone removed the relay: %s", units["transport"])
	}
	// The relay is reached only through the system PAC, so Claude Code's own
	// settings route its model calls to telemetry.
	routed := activation.ResolveElection(claudeSettingsPath(home)).Routed
	if len(routed) != 1 || routed[0] != activation.LaneTelemetry {
		t.Errorf("Claude Code's settings route model calls through %v, want telemetry only", routed)
	}
	if _, present := gatewayservice.CurrentEnv(home); present {
		t.Error("the gateway base URL survived, pointing Claude Code at a daemon that is gone")
	}
	if !fileExists(scannerUnitOnDisk(t)) {
		t.Error("the switch removed the scanner; it is the one resident process standalone needs")
	}
	if !strings.Contains(out, "inference provider") {
		t.Errorf("the switch skipped the inference providers:\n%s", out)
	}
	if !strings.Contains(out, "server lanes") || !strings.Contains(out, "removed gateway") {
		t.Errorf("the summary does not say which lane was removed:\n%s", out)
	}

	// Idempotent: a second run finds nothing to remove and says so.
	again := initStandalone(t, "claude-code")
	if !strings.Contains(again, "server lanes") || !strings.Contains(again, "none installed") {
		t.Errorf("a re-run does not report that no server lane is left:\n%s", again)
	}
	if !fileExists(scannerUnitOnDisk(t)) {
		t.Error("a re-run removed the scanner")
	}
}

func TestInitStandaloneOverACodexCloudInstallKeepsItsTelemetry(t *testing.T) {
	skipUnlessSupervised(t)
	isolateStandaloneHome(t)
	home := cloudInstall(t, "codex")
	if !providers.HasOwnedCodexOtel(providers.CodexConfigTOMLPath()) {
		t.Fatal("the codex cloud fixture wrote no [otel] block")
	}

	out := initStandalone(t, "codex")

	units := serverLaneUnits(home)
	if !fileExists(units["telemetry"]) {
		t.Errorf("the switch to standalone removed the telemetry lane: %s", units["telemetry"])
	}
	// Codex's routing is the system PAC, so its relay stays where one exists.
	if hasTransportArm(provider.Codex) && !fileExists(units["transport"]) {
		t.Errorf("the switch to standalone removed Codex's relay: %s", units["transport"])
	}
	if !providers.HasOwnedCodexOtel(providers.CodexConfigTOMLPath()) {
		t.Errorf("Codex no longer exports to the telemetry lane, which records it locally in standalone:\n%s", out)
	}
}

// A machine with another tool still registered keeps the shared daemons for
// that tool, and only the switching tool stops using them.
func TestInitStandaloneKeepsTheLanesAnotherCloudToolStillUses(t *testing.T) {
	skipUnlessSupervised(t)
	isolateStandaloneHome(t)
	home := cloudInstall(t, "claude-code", "codex")

	out := initStandalone(t, "claude-code")

	for _, lane := range []string{"telemetry", "transport"} {
		// The relay is reached only through the system PAC, so where the
		// platform has none (Linux) the cloud install never had one to keep.
		if lane == "transport" && !hasTransportArm(provider.Codex) {
			continue
		}
		if unit := serverLaneUnits(home)[lane]; !fileExists(unit) {
			t.Errorf("the %s unit was removed while Codex is still a cloud install: %s", lane, unit)
		}
	}
	// Standalone Claude Code keeps telemetry (it records locally) and leaves
	// only the gateway.
	routed := activation.ResolveElection(claudeSettingsPath(home)).Routed
	if len(routed) != 1 || routed[0] != activation.LaneTelemetry {
		t.Errorf("standalone Claude Code is routed through %v, want telemetry only", routed)
	}
	if _, present := gatewayservice.CurrentEnv(home); present {
		t.Error("standalone Claude Code still points at the gateway")
	}
	if !providers.HasOwnedCodexOtel(providers.CodexConfigTOMLPath()) {
		t.Error("the switch of Claude Code removed cloud Codex's telemetry pointer")
	}
	if !strings.Contains(out, "gateway kept") || !strings.Contains(out, "codex") {
		t.Errorf("the summary does not say the gateway was kept for codex:\n%s", out)
	}
	if mode, _ := devconfig.ResolveModeFor("codex"); mode != devconfig.ModeCloud {
		t.Errorf("codex mode = %q, want it left cloud", mode)
	}
}

// A managed lock on mode outranks dev.json: the tool stays a governed cloud
// install, so its lanes must stay with it.
func TestInitStandaloneLeavesTheLanesOfAToolLockedToCloud(t *testing.T) {
	skipUnlessSupervised(t)
	isolateStandaloneHome(t)
	home := cloudInstall(t, "claude-code")
	managed := filepath.Join(t.TempDir(), "managed.json")
	writeFile(t, managed, `{"mode":"cloud","locked":["mode"]}`)
	t.Setenv(devconfig.EnvManagedConfig, managed)

	out := initStandalone(t, "claude-code")

	for lane, unit := range serverLaneUnits(home) {
		// No system PAC (Linux): the cloud install never had a relay to keep.
		if lane == "transport" && !hasTransportArm(provider.ClaudeCode) {
			continue
		}
		if !fileExists(unit) {
			t.Errorf("the %s unit of a tool locked to cloud was removed", lane)
		}
	}
	if len(activation.ResolveElection(claudeSettingsPath(home)).Routed) == 0 {
		t.Error("a tool locked to cloud was taken off its lanes")
	}
	if !strings.Contains(out, "server lanes") || !strings.Contains(out, "managed config") {
		t.Errorf("the summary does not say the lock kept the tool in cloud mode:\n%s", out)
	}
}
