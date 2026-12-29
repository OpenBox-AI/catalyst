package main

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// runInitStandalone is `openbox init --provider <tool> --standalone`: an
// install that works with no OpenBox account. It mints (or reuses) the local
// identity, writes the tool's dev.json with mode standalone and telemetry off,
// installs the tool's hooks through the same provider installer a registered
// install uses, runs the registered init steps and sets up the local model
// service, and starts the resident safety scanner. It never logs
// in, registers an agent, mints a workload token, or installs the gateway,
// telemetry or transport lanes; none of those has anything to talk to in this
// mode. On a machine switching from a cloud install it takes the tool off
// those lanes, and removes them once no installed tool is a cloud install.
func (a *app) runInitStandalone(tool string) int {
	inst, err := providers.Lookup(tool)
	if err != nil {
		return a.errorf("%v", err)
	}
	release, err := devconfig.BindProvider(tool)
	if err != nil {
		return a.errorf("cannot resolve %s's identity store: %v", tool, err)
	}
	defer release()

	home, err := devconfig.Home()
	if err != nil {
		return a.errorf("%v", err)
	}
	if err := prepareInitSafetyDir(home); err != nil {
		return a.errorf("%v", err)
	}
	if err := devconfig.RecordConfigFolder(); err != nil {
		return a.errorf("record the config folder for managed hooks: %v", err)
	}
	id, err := identity.Ensure(home)
	if err != nil {
		return a.errorf("%v", err)
	}
	cfgPath, err := devconfig.DevConfigWritePathFor(tool)
	if err != nil {
		return a.errorf("cannot resolve %s's dev.json: %v", tool, err)
	}

	// A tool that already has a registered agent keeps its id: its
	// registered credentials stay where they are, and a later login claims
	// that agent by this id. Only a tool with no agent gets the local one.
	// A config that does not load is left to WriteConfig, which repairs it
	// or refuses it; it has no agent id to keep.
	agentID, agentNote := id.AgentID, "local; never registered"
	if existing, err := devconfig.Load(cfgPath); err == nil && existing.AgentID != "" && existing.AgentID != id.AgentID {
		agentID, agentNote = existing.AgentID, "registered earlier; kept for a later login"
	}

	// The mode is written before the hooks are: a session already running
	// picks the new hooks up immediately, and must find them standalone from
	// their first event rather than briefly a registered install with no
	// credentials.
	// Telemetry is on in standalone too: the telemetry lane records this
	// tool's model calls on this machine and sends nothing to a server.
	telemetryOn := true
	if err := devconfig.WriteConfig(cfgPath, devconfig.Update{
		Mode:      devconfig.ModeStandalone,
		AgentID:   agentID,
		Telemetry: &telemetryOn,
	}); err != nil {
		return a.errorf("write %s: %v", cfgPath, err)
	}
	// The installer requires an agent id (the org gate keys on it) and merges
	// its own keys over the file just written, leaving the mode in place.
	// The scanner's hook guard lets go of this tool's entries while the
	// installer rewrites them, and records the new ones after.
	rearm := a.pauseHookGuard(store.Dir(home), tool)
	err = inst.Install(provider.CredentialRef{AgentID: agentID})
	rearm()
	if err != nil {
		return a.errorf("writing %s config failed: %v", tool, err)
	}

	fmt.Fprintf(a.stdout, "Standalone install for %s\n", tool)
	a.row("identity", "%s", identity.Path(home))
	a.row("agent id", "%s (%s)", agentID, agentNote)
	a.row("config", "%s (mode: %s, telemetry: on, recorded on this machine)", cfgPath, devconfig.ModeStandalone)
	a.row("skipped", "login, agent registration, workload token")
	lanesOK := a.stopGatewayLane(tool)
	// A tool a lock keeps in cloud mode keeps its cloud lanes and needs nothing
	// here. A lane that does not come up is reported, not fatal: the hooks
	// still record and gate the tool itself.
	if lanesOK && toolStandalone(tool) && !a.setupStandaloneLanes(tool) {
		if setuptransaction.Active() {
			return a.errorf("required model-call lane setup failed")
		}
		a.row("lanes", "NOT ALL UP; some model calls are not recorded until they are. "+
			"See the warning above, then run init again")
	}
	// The hooks go in the agent's administrator-owned file, through one
	// administrator step; without one the install stops here.
	if !a.installManagedHooks(tool) {
		return exitError
	}

	a.ensureSafetyDefaults()
	if err := a.setupScanner(home); err != nil && setuptransaction.Active() {
		return a.errorf("required scanner setup failed: %v", err)
	}
	_ = a.setupResources(home)
	a.reportStandaloneRelease()
	runInitHooks(a)
	a.setupLMS(a.homeDir())

	fmt.Fprintf(a.stdout, "\nNo OpenBox account is used in standalone mode.\n")
	if !lanesOK {
		return a.errorf("a lane that talks to an OpenBox server could not be removed; " +
			"see the server lanes row above, resolve it, then run init again")
	}
	fmt.Fprintf(a.stdout, "Done. `openbox doctor` explains every value above, and where it came from.\n")
	return exitOK
}

// The hook guard and settings can both create the safety directory before the
// scanner starts. On Windows, create it with the scanner's private DACL first.
func prepareInitSafetyDir(openboxHome string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	return store.EnsurePrivateDir(store.Dir(openboxHome))
}

// setupScanner installs and starts the resident safety scanner, the process
// that checks the threat rules that only watch. A failure is reported in the
// summary and init carries on: the hook's own checks do not need the scanner,
// and doctor shows its state.
func (a *app) setupScanner(openboxHome string) error {
	dir := store.Dir(openboxHome)
	socket := store.SocketPath(dir)
	spec := laneservice.Scanner(socket, dir, false)
	if runtime.GOOS == "windows" {
		spec = spec.WithEnv(map[string]string{devconfig.EnvHome: openboxHome})
	}
	summary, err := a.installScanner(spec, socket)
	if err != nil {
		a.row("scanner", "NOT RUNNING: %v; the threat rules that only watch are not checked until it runs. "+
			"Re-run init, or run `openbox scanner` in a terminal", err)
		return err
	}
	a.row("scanner", "%s", summary)
	return nil
}

// installScanner keeps a verified current unit or replaces it and proves readiness.
func (a *app) installScanner(spec laneservice.Spec, socket string) (string, error) {
	binPath, err := a.selfPath()
	if err != nil {
		return "", err
	}
	homeDir := a.homeDir()
	id := identityOf(spec, homeDir)
	if reuseLane(spec, id, binPath, socket, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		status, err := doctorScannerStatus(ctx, socket)
		return err == nil && status.BinaryVersion == version && status.CorpusVersion == "atr-"+atr.RuntimeTag
	}) {
		return fmt.Sprintf("already running (%s)", id.unitPath), nil
	}
	if err := captureSetupService(id); err != nil {
		return "", err
	}
	existed := id.installed()
	if existed {
		if err := a.stopForReplacement(id); err != nil {
			return "", err
		}
	}
	if err := installLaneUnitFn(spec, runtime.GOOS, homeDir, binPath); err != nil {
		traceUnit("scanner", "write", err, map[string]any{"unit": id.unitPath})
		return "", err
	}
	traceUnit("scanner", "write", nil, map[string]any{"unit": id.unitPath})
	if err := a.loadUnit(id); err != nil {
		traceUnit("scanner", "start", err, map[string]any{"unit": id.unitPath})
		if runtime.GOOS == "windows" && !existed {
			err = errors.Join(err, uninstallLaneUnitFn(spec, runtime.GOOS, homeDir))
		}
		return "", fmt.Errorf("wrote %s but could not start it (%w)", id.unitPath, err)
	}
	traceUnit("scanner", "start", nil, map[string]any{"unit": id.unitPath})
	// A supervisor that accepted the unit has not proved the scanner runs:
	// only an answer on its socket does. One that never answers is stopped
	// and removed, so a KeepAlive job does not restart-loop behind a summary
	// that says it is running.
	if err := waitForScannerFn(id, socket, laneReadyCeiling); err != nil {
		traceUnit("scanner", "ready-proof", err, map[string]any{"socket": socket})
		a.unloadUnit(id)
		if rmErr := uninstallLaneUnitFn(spec, runtime.GOOS, homeDir); rmErr != nil {
			fmt.Fprintf(a.stderr, "warning: could not remove %s: %v\n", id.unitPath, rmErr)
		}
		return "", fmt.Errorf("did not answer on %s: %w; see %s", socket, err, spec.LogPath(homeDir))
	}
	traceUnit("scanner", "ready-proof", nil, map[string]any{"socket": socket})
	return fmt.Sprintf("installed and started (%s)", id.unitPath), nil
}

var waitForScannerFn = func(id laneIdentity, socket string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	return waitForLaneReady(id, func(remaining time.Duration) error {
		if runtime.GOOS == "windows" && id.unitPath != "" {
			return laneservice.WindowsScannerReady(id.homeDir, socket, deadline)
		}
		// Dial, write and read have separate deadlines.
		budget := max(time.Nanosecond, min(time.Second, remaining/3))
		client := scanner.Client{Socket: socket, Deadline: budget, AckWait: budget}
		_, err := client.Status(context.Background())
		return err
	}, timeout)
}
