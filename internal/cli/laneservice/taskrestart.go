package laneservice

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
)

func WindowsTaskNeedsReconcile(home, label string) (bool, error) {
	return reconcileWindowsTask(home, label, false, time.Time{})
}

// WindowsRestartExistingTask updates a legacy action and recycles an active
// per-user task when its running process no longer matches the stable runtime.
func WindowsRestartExistingTask(home, label string) error {
	return WindowsRestartExistingTaskUntil(home, label, time.Time{})
}

// WindowsRestartExistingTaskUntil uses the remaining Desktop startup budget
// for scanner readiness. A zero deadline uses the normal task readiness wait.
func WindowsRestartExistingTaskUntil(home, label string, deadline time.Time) error {
	_, err := reconcileWindowsTask(home, label, true, deadline)
	return err
}

var errWindowsTaskNotReady = errors.New("Windows task did not start a fresh, healthy OpenBox process before the deadline")

func reconcileWindowsTask(home, label string, apply bool, deadline time.Time) (needed bool, resultErr error) {
	intentPath := RestartIntent(home, label)
	prior, err := WindowsSnapshotTask(home, label)
	if err != nil {
		return false, err
	}
	if !prior.Exists {
		if apply {
			return false, ClearRestartIntent(intentPath)
		}
		return false, nil
	}
	bin := windowsLaneExecutable(home)
	if info, err := os.Lstat(bin); errors.Is(err, os.ErrNotExist) {
		bin = windowsStableExecutable(home)
	} else if err != nil {
		return false, err
	} else if !info.Mode().IsRegular() {
		return false, errors.New("the Windows lane runtime is not a regular file")
	}
	desired, migrate, err := retargetWindowsTask(prior.XML, bin)
	if err != nil {
		return false, err
	}
	priorIdentity, err := windowsTaskRestartRevision(prior.XML, prior.liveDACL)
	if err != nil {
		return false, err
	}
	pending, err := ReadRestartIntent(intentPath, priorIdentity)
	if err != nil {
		return false, err
	}
	active := prior.Enabled && (prior.Running || pending)
	stopDisabled := !prior.Enabled && prior.Running
	if !apply && (migrate || pending || stopDisabled) {
		return true, nil
	}
	if !deadline.IsZero() && !time.Now().Before(deadline) {
		return true, errWindowsTaskNotReady
	}
	defer func() {
		if pending && resultErr == nil {
			resultErr = ClearRestartIntent(intentPath)
		}
	}()
	if stopDisabled {
		if err := stopTaskState(home, label, prior); err != nil {
			return true, err
		}
		if !migrate {
			return true, nil
		}
		// Inspect the stopped registration before attempting an upgrade.
		stopped, err := WindowsSnapshotTask(home, label)
		if err != nil {
			return true, err
		}
		if !stopped.Exists || stopped.Enabled || stopped.Running || stopped.liveDACL != prior.liveDACL ||
			!equivalentTaskXML(stopped.XML, prior.XML) {
			return true, errors.New("Windows task changed while stopping the disabled lane")
		}
		prior = stopped
	}
	if !migrate && !active {
		return false, nil
	}
	name, sid, err := taskIdentity(home, label)
	if err != nil {
		return false, err
	}
	if err := validateTaskXML(desired, home, label, name, sid); err != nil {
		return false, err
	}
	config, err := ReadWindowsTaskConfig(WindowsTaskPath(home, label))
	if err != nil {
		return false, err
	}
	var previousPID uint32
	if prior.Enabled && prior.Running {
		observed, ready, err := observeWindowsTask(config, name, sid, bin, prior, deadline)
		if err != nil {
			return false, err
		}
		previousPID = observed.processID
		if !migrate && (!apply || ready) {
			return !ready, nil
		}
		if !migrate && label == ScannerLabel && observed.currentImage && !deadline.IsZero() {
			// Give the current scanner time to open its pipe. Reserve time for
			// one fenced restart if that process remains unhealthy.
			grace := time.Now().Add(time.Until(deadline) / 2)
			observed, err = waitForWindowsTask(config, name, sid, bin, prior, 0, grace)
			if err == nil || !errors.Is(err, errWindowsTaskNotReady) {
				return err != nil, err
			}
			if !observed.Exists || !observed.Running || observed.Enabled != prior.Enabled ||
				observed.XML != prior.XML || observed.liveDACL != prior.liveDACL {
				return true, errors.New("Windows task changed while waiting for the scanner")
			}
			previousPID = observed.processID
		}
	}

	if !deadline.IsZero() && !time.Now().Before(deadline) {
		return true, errWindowsTaskNotReady
	}
	if active && !pending {
		desiredIdentity, err := windowsTaskRestartRevision(desired, prior.liveDACL)
		if err != nil {
			return false, err
		}
		if err := WriteRestartIntent(intentPath, priorIdentity, desiredIdentity); err != nil {
			return false, err
		}
		pending = true
	}
	req := taskMutation("restart", name, sid, prior)
	req.XML, req.Enabled, req.Running = desired, prior.Enabled, active
	var current WindowsTaskState
	if migrate {
		current, err = upgradeWindowsTaskRegistration(name, sid, prior, desired, active)
	} else {
		current, err = taskCall(req)
	}
	if err == nil && active {
		_, err = waitForWindowsTask(config, name, sid, bin, current, previousPID, windowsTaskReadinessDeadline(label, deadline))
	}
	if err == nil {
		return true, nil
	}
	if migrate {
		restoreErr := restoreWindowsUpgradeTask(config, name, sid, prior, desired, bin, active)
		if restoreErr == nil {
			restoreErr = ClearRestartIntent(intentPath)
		}
		return true, errors.Join(err, restoreErr)
	}
	return true, err
}

// Re-register without changing Enabled, then fence a separate start against
// the actual registration readback. A crash in between leaves the intent
// eligible for retry without mistaking our own transition for a user disable.
func upgradeWindowsTaskRegistration(name, sid string, prior WindowsTaskState, desired string, active bool) (WindowsTaskState, error) {
	req := taskMutation("upgrade", name, sid, prior)
	req.XML, req.Enabled, req.DACL, req.StopActive = desired, prior.Enabled, prior.liveDACL, active
	installed, err := taskCall(req)
	if err != nil || !active {
		return installed, err
	}
	restart := taskMutation("restart", name, sid, installed)
	restart.XML, restart.Enabled, restart.Running = installed.XML, prior.Enabled, true
	return taskCall(restart)
}

func restoreWindowsUpgradeTask(config WindowsTaskConfig, name, sid string, prior WindowsTaskState, desired, bin string, wasActive bool) error {
	current, err := recoveryTaskState(config.Home, config.Label, prior, []string{desired})
	if err != nil {
		return err
	}
	if !current.Exists || current.liveDACL != prior.liveDACL || current.Enabled != prior.Enabled {
		return errors.New("Windows task permissions or enablement changed during recovery")
	}
	restored, err := upgradeWindowsTaskRegistration(name, sid, current, prior.XML, wasActive)
	if err != nil {
		return fmt.Errorf("restore previous Windows task: %w", err)
	}
	if !wasActive {
		return nil
	}
	oldBin := windowsStableExecutable(config.Home)
	if windowsSamePath(oldBin, bin) {
		oldBin = windowsLaneExecutable(config.Home)
	}
	_, err = waitForWindowsTask(config, name, sid, oldBin, restored, 0, windowsTaskReadinessDeadline(config.Label, time.Time{}))
	return err
}

func windowsTaskRestartRevision(body, dacl string) (string, error) {
	definition, _, err := normalizeTaskDefinition(body)
	if err != nil {
		return "", err
	}
	encoded, err := xml.Marshal(definition)
	if err != nil {
		return "", err
	}
	return string(encoded) + "\n" + dacl, nil
}

func windowsTaskReadinessDeadline(label string, startupDeadline time.Time) time.Time {
	deadline := time.Now().Add(10 * time.Second)
	if !startupDeadline.IsZero() && (label == ScannerLabel || startupDeadline.Before(deadline)) {
		return startupDeadline
	}
	return deadline
}

func waitForWindowsTask(config WindowsTaskConfig, name, sid, bin string, current WindowsTaskState, previousPID uint32, deadline time.Time) (WindowsTaskState, error) {
	last := current
	for time.Now().Before(deadline) {
		state, ready, err := observeWindowsTask(config, name, sid, bin, current, deadline)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && !time.Now().Before(deadline) {
				break
			}
			return state, err
		}
		last = state
		if ready && state.processID != previousPID {
			return state, nil
		}
		time.Sleep(min(time.Until(deadline), 150*time.Millisecond))
	}
	return last, errWindowsTaskNotReady
}

var windowsScannerHealthy = func(socket string, deadline time.Time, pid uint32) bool {
	timeout := time.Second
	if !deadline.IsZero() {
		// The client applies independent deadlines to dial, write and read.
		timeout = min(timeout, time.Until(deadline)/3)
		if timeout <= 0 {
			return false
		}
	}
	c := &scanner.Client{Socket: socket, ExpectedWindowsPID: pid, Deadline: timeout, AckWait: timeout}
	_, err := c.Status(context.Background())
	return err == nil
}

func observeWindowsTask(config WindowsTaskConfig, name, sid, bin string, expected WindowsTaskState, deadline time.Time) (WindowsTaskState, bool, error) {
	req := taskMutation("observe", name, sid, expected)
	req.Executable, req.Arguments = bin, WindowsTaskArgs(WindowsTaskPath(config.Home, config.Label))
	var socket string
	for i := 1; i+1 < len(config.Args); i++ {
		switch config.Args[i] {
		case "--addr":
			req.ListenHost, req.ListenPort, _ = net.SplitHostPort(config.Args[i+1])
		case "--socket":
			socket = config.Args[i+1]
		}
	}
	if req.ListenPort == "" && socket == "" {
		return WindowsTaskState{}, false, errors.New("Windows task does not declare a verifiable listener")
	}
	state, err := taskCallUntil(req, deadline)
	if err != nil || !state.Enabled || !state.Running || state.processID == 0 || !state.currentImage {
		return state, false, err
	}
	if socket != "" {
		return state, windowsScannerHealthy(socket, deadline, state.processID), nil
	}
	return state, state.listening, nil
}
