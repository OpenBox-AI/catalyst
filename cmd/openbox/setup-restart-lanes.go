package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

// restartDesktopLanes reconciles installed services without running init or
// changing provider settings.
func (a *app) restartDesktopLanes(deadline time.Time) error {
	storeHome, err := devconfig.Home()
	if err != nil {
		return err
	}
	// The CLI dispatcher holds the protection lock for setup restart-lanes.
	if lifecycle, err := readProtection(storeHome); err != nil || lifecycle != nil {
		return err
	}
	bin, err := a.selfPath()
	if err != nil {
		return err
	}
	return readindex.BeforeMigration(storeHome, func() error {
		return restartInstalledLanes(runtime.GOOS, bin, a.desktopRestartLanes(), deadline)
	})
}

// repairCodexConfig undoes damage an earlier version did to Codex's
// config.toml, which keeps Codex from starting. The app checks its services
// on every start, so nobody has to find a button for it. It never fails that
// check: what cannot be done now is tried again at the next start.
func (a *app) repairCodexConfig() {
	path := providers.CodexConfigTOMLPath()
	if !providers.NeedsCodexOtelRepair(path) {
		return
	}
	home, err := devconfig.Home()
	if err != nil {
		return
	}
	unlock, err := lockProtection(home)
	if err != nil {
		return
	}
	defer unlock()
	// A pause or a removal puts the file back itself.
	if lifecycle, err := readProtection(home); err != nil || lifecycle != nil {
		return
	}
	// Neither may the file change under a setup that can still be rolled back.
	if pending, err := setupPending(); err != nil || pending["recovery_required"] == true {
		return
	}
	if _, err := providers.RepairCodexOtel(path); err != nil {
		fmt.Fprintf(a.stderr, "warning: could not repair Codex's config.toml: %v\n", err)
	}
}

func (a *app) desktopRestartLanes() []laneIdentity {
	lanes := desktopLaneIdentities(a.homeDir())
	if a.managedRelay {
		// Relay now runs only under the administrator-owned system supervisor.
		lanes = slices.DeleteFunc(lanes, func(id laneIdentity) bool { return id.serviceLabel == laneservice.Transport("", "", false).Label })
	}
	return lanes
}

func desktopLaneIdentities(home string) []laneIdentity {
	lanes := []laneIdentity{
		gatewayIdentity(home),
		identityOf(laneservice.Telemetry("", "", false), home),
		identityOf(laneservice.Transport("", "", false), home),
		identityOf(laneservice.Scanner("", "", false), home),
	}
	// The resource lane has no Windows task to reconcile.
	if runtime.GOOS != "windows" {
		lanes = append(lanes, identityOf(resourcesUnitSpec(), home))
	}
	return lanes
}

func (a *app) desktopLanesNeedReconcile() (bool, error) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		return false, nil
	}
	storeHome, err := devconfig.Home()
	if err != nil {
		return false, err
	}
	if lifecycle, err := readProtection(storeHome); err != nil || lifecycle != nil {
		return false, err
	}
	bin, err := a.selfPath()
	if err != nil {
		return false, err
	}
	var needed bool
	var failures error
	for _, lane := range a.desktopRestartLanes() {
		var changed bool
		var err error
		switch runtime.GOOS {
		case "darwin":
			changed, err = reconcileLaunchAgent(bin, lane, false, time.Time{})
		case "windows":
			changed, err = laneservice.WindowsTaskNeedsReconcile(lane.homeDir, lane.serviceLabel)
		}
		needed = needed || changed
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("verify OpenBox lane %s: %w", lane.serviceLabel, err))
		}
	}
	return needed, failures
}

func restartInstalledLanes(goos, bin string, lanes []laneIdentity, deadline time.Time) error {
	var failures error
	for _, lane := range lanes {
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return errors.Join(failures, errStartupLaneDeadline)
		}
		if err := restartInstalledLane(goos, bin, lane, deadline); err != nil {
			err = fmt.Errorf("restart OpenBox lane %s: %w", lane.serviceLabel, err)
			if goos == "linux" {
				return err
			}
			failures = errors.Join(failures, err)
		}
	}
	return failures
}

func restartInstalledLane(goos, bin string, lane laneIdentity, deadline time.Time) error {
	if goos == "windows" {
		return laneservice.WindowsRestartExistingTaskUntil(lane.homeDir, lane.serviceLabel, deadline)
	}
	if goos == "darwin" {
		_, err := reconcileLaunchAgent(bin, lane, true, deadline)
		return err
	}
	if lane.unitPath == "" {
		return nil
	}
	raw, err := os.ReadFile(lane.unitPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	args := parseUnitArgs(goos, string(raw))
	if len(args) == 0 || filepath.Clean(args[0]) != filepath.Clean(bin) {
		return errors.New("the installed unit does not point to this OpenBox helper")
	}
	switch goos {
	case "linux":
		loaded, err := readSupervisor("systemctl", "--user", "show", "--property=ExecStart", "--value", lane.systemdUnit)
		if err != nil {
			return err
		}
		entry, startsWithPath := strings.CutPrefix(loaded, "{ path=")
		program, remaining, hasDelimiter := strings.Cut(entry, " ;")
		if !startsWithPath || !hasDelimiter || filepath.Clean(program) != filepath.Clean(bin) || strings.Contains(remaining, "{ path=") {
			return errors.New("the loaded systemd unit does not point to this OpenBox helper")
		}
		return run("systemctl", "--user", "try-restart", lane.systemdUnit)
	}
	return nil
}
