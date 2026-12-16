//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
)

// setupResources installs and starts the resource lane, the process that
// watches memory and the heavy work agents start. A failure is reported in
// the summary and init carries on: nothing a hook decides depends on it, and
// doctor shows its state.
func (a *app) setupResources(openboxHome string) error {
	dir := resourcesDir(openboxHome)
	summary, err := a.installResources(laneservice.Resources(dir, false), lane.SocketPath(dir), nil)
	if err != nil {
		a.row("resources", "NOT RUNNING: %v; memory and agent workload are not watched until it runs. "+
			"Re-run init, or run `openbox resources serve` in a terminal", err)
		return err
	}
	a.row("resources", "%s", summary)
	return nil
}

// installResources keeps a verified current unit or replaces it and proves readiness.
func (a *app) installResources(spec laneservice.Spec, socket string, startup context.Context) (string, error) {
	binPath, err := a.selfPath()
	if err != nil {
		return "", err
	}
	homeDir := a.homeDir()
	id := identityOf(spec, homeDir)
	if startup == nil && reuseLane(spec, id, binPath, socket, func() bool {
		_, err := fetchResourcesStatus(socket, 2*time.Second)
		return err == nil
	}) {
		return fmt.Sprintf("already running (%s)", id.unitPath), nil
	}
	if err := captureSetupService(id); err != nil {
		return "", err
	}
	start := a.loadUnit
	stop := func(id laneIdentity) error { return stopUnit(id) }
	reload := func() error { return run("systemctl", "--user", "daemon-reload") }
	if startup != nil {
		if err := startup.Err(); err != nil {
			return "", err
		}
		call := func(name string, args ...string) error {
			_, err := resourceSupervisor(startup, name, args...)
			return err
		}
		// The missing-only path never uses launchctl load -w, which can
		// override a disabled job. It does not take over an existing unit.
		start = func(id laneIdentity) error {
			if runtime.GOOS == "darwin" {
				return call("launchctl", "bootstrap", "gui/"+currentUID(), id.unitPath)
			}
			if err := call("systemctl", "--user", "daemon-reload"); err != nil {
				return err
			}
			return call("systemctl", "--user", "enable", "--now", id.systemdUnit)
		}
		stop = func(id laneIdentity) error {
			if runtime.GOOS == "darwin" {
				return call("launchctl", "bootout", "gui/"+currentUID()+"/"+id.launchdLabel)
			}
			return call("systemctl", "--user", "disable", "--now", id.systemdUnit)
		}
		reload = func() error { return call("systemctl", "--user", "daemon-reload") }
	}
	existed := id.installed()
	if existed {
		if startup != nil {
			return "", errors.New("resource unit appeared during installation; left unchanged")
		}
		if err := a.stopForReplacement(id); err != nil {
			return "", err
		}
	}
	if err := installLaneUnitFn(spec, runtime.GOOS, homeDir, binPath); err != nil {
		traceUnit("resources", "write", err, map[string]any{"unit": id.unitPath})
		return "", err
	}
	traceUnit("resources", "write", nil, map[string]any{"unit": id.unitPath})
	// Only a definition created by this attempt is ours to remove if the
	// supervisor rejects the start. Keep any previous or replaced file.
	written, statErr := os.Lstat(id.unitPath)
	if err := start(id); err != nil {
		traceUnit("resources", "start", err, map[string]any{"unit": id.unitPath})
		if !existed && statErr == nil && written.Mode().IsRegular() {
			now, checkErr := os.Lstat(id.unitPath)
			if checkErr == nil && os.SameFile(written, now) && now.ModTime() == written.ModTime() && now.Size() == written.Size() {
				rmErr := uninstallLaneUnitFn(spec, runtime.GOOS, homeDir)
				if rmErr == nil && runtime.GOOS == "linux" {
					rmErr = reload()
				}
				err = errors.Join(err, rmErr)
			}
		}
		return "", fmt.Errorf("could not start %s: %w", id.unitPath, err)
	}
	traceUnit("resources", "start", nil, map[string]any{"unit": id.unitPath})
	timeout := laneReadyCeiling
	if startup != nil {
		deadline, _ := startup.Deadline()
		// Reserve time to clean up if the new process does not answer.
		timeout = min(timeout, time.Until(deadline)-time.Second)
	}
	if err := waitForResourcesFn(id, socket, timeout); err != nil {
		traceUnit("resources", "ready-proof", err, map[string]any{"socket": socket})
		if stopErr := stop(id); stopErr != nil && !supervisorJobAbsent(stopErr) && startup != nil {
			return "", errors.Join(err, fmt.Errorf("could not stop the new resource unit: %w", stopErr))
		}
		if rmErr := uninstallLaneUnitFn(spec, runtime.GOOS, homeDir); rmErr != nil {
			fmt.Fprintf(a.stderr, "warning: could not remove %s: %v\n", id.unitPath, rmErr)
		}
		return "", fmt.Errorf("did not answer on %s: %w; see %s", socket, err, spec.LogPath(homeDir))
	}
	traceUnit("resources", "ready-proof", nil, map[string]any{"socket": socket})
	return fmt.Sprintf("installed and started (%s)", id.unitPath), nil
}

var waitForResourcesFn = func(id laneIdentity, socket string, timeout time.Duration) error {
	return waitForLaneReady(id, func(remaining time.Duration) error {
		_, err := fetchResourcesStatus(socket, min(remaining, 2*time.Second))
		return err
	}, timeout)
}
