package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
)

type launchAgentJob struct {
	program, path string
	state         string
	pid           int
	runs          uint64
	lastExit      string
}

var errStartupLaneDeadline = errors.New("OpenBox startup readiness deadline expired")
var errLaunchAgentNotReady = errors.New("launch agent did not load a fresh, healthy OpenBox process before the deadline")
var errLaunchAgentChanged = errors.New("launch agent changed during reconciliation")

func (j launchAgentJob) starting() bool {
	return j.state == "spawn scheduled" || j.state == "starting"
}

func readLaunchAgentJob(job string) (launchAgentJob, error) {
	return readLaunchAgentJobWith(readSupervisor, job)
}

func readLaunchAgentJobWith(read func(string, ...string) (string, error), job string) (launchAgentJob, error) {
	out, err := read("launchctl", "print", job)
	if err != nil && launchdPrintSaysAbsent(err) {
		return launchAgentJob{}, nil
	}
	if err != nil {
		return launchAgentJob{}, err
	}
	var loaded launchAgentJob
	for line := range strings.Lines(out) {
		field, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " = ")
		switch field {
		case "\tprogram":
			loaded.program = value
		case "\tpath":
			loaded.path = value
		case "\tstate":
			loaded.state = value
		case "\tpid":
			loaded.pid, err = strconv.Atoi(value)
			if err != nil || loaded.pid <= 0 {
				return loaded, errors.New("launchd returned an invalid process identity")
			}
		case "\truns":
			loaded.runs, _ = strconv.ParseUint(value, 10, 64)
		case "\tlast exit code":
			if _, err := strconv.Atoi(value); err == nil && loaded.lastExit == "" {
				loaded.lastExit = "exit code " + value
			}
		case "\tlast exit reason":
			loaded.lastExit = value
		}
	}
	if loaded.program == "" || loaded.path == "" {
		return loaded, errors.New("launchd did not report the loaded job's program and definition path")
	}
	return loaded, nil
}

func knownLaunchAgentTarget(path, bin string, lane laneIdentity) bool {
	path = filepath.Clean(path)
	if path == filepath.Clean(bin) {
		return true
	}
	// These are the two per-machine/per-user Applications layouts used by
	// the former desktop bundle definition. A custom path requires setup.
	// The app is Catalyst.app; OpenBox.app was its name before.
	if filepath.Clean(bin) != filepath.Join(lane.homeDir, ".local", "bin", "openbox") {
		return false
	}
	for _, app := range []string{"Catalyst.app", "OpenBox.app"} {
		helper := filepath.Join(app, "Contents", "MacOS", "openbox")
		if path == filepath.Join("/Applications", helper) || path == filepath.Join(lane.homeDir, "Applications", helper) {
			return true
		}
	}
	return false
}

func launchAgentDisabled(domain, label string, fallback bool) (bool, error) {
	return launchAgentDisabledWith(readSupervisor, domain, label, fallback)
}

func launchAgentDisabledWith(read func(string, ...string) (string, error), domain, label string, fallback bool) (bool, error) {
	out, err := read("launchctl", "print-disabled", domain)
	if err != nil {
		return false, err
	}
	prefix := strconv.Quote(label) + " => "
	for line := range strings.Lines(out) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			switch value {
			case "enabled", "false":
				return false, nil
			case "disabled", "true":
				return true, nil
			default:
				return false, errors.New("launchd returned an unrecognized enablement state")
			}
		}
	}
	return fallback, nil
}

func reconcileLaunchAgent(bin string, lane laneIdentity, apply bool, startupDeadline time.Time) (needed bool, resultErr error) {
	if lane.unitPath == "" {
		return false, nil
	}
	intentPath := laneservice.RestartIntent(lane.homeDir, lane.serviceLabel)
	info, err := os.Lstat(lane.unitPath)
	if errors.Is(err, os.ErrNotExist) {
		if apply {
			return false, laneservice.ClearRestartIntent(intentPath)
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1024*1024 {
		return false, errors.New("the installed launch agent is not a regular plist below 1 MiB")
	}
	raw, err := os.ReadFile(lane.unitPath)
	if err != nil {
		return false, err
	}
	def, err := readLaunchAgent(raw)
	if err != nil {
		return false, err
	}
	verb := strings.TrimPrefix(lane.serviceLabel, "ai.openbox.")
	scanner := verb == "scanner"
	if def.label != lane.launchdLabel || def.argv[1].value != verb || !knownLaunchAgentTarget(def.executable(), bin, lane) {
		return false, errors.New("the installed launch agent is not an owned OpenBox lane definition")
	}
	bin = filepath.Clean(bin)
	domain := "gui/" + currentUID()
	job := domain + "/" + lane.launchdLabel
	loaded, err := readLaunchAgentJob(job)
	if err != nil {
		return false, err
	}
	if loaded.program != "" && (filepath.Clean(loaded.path) != filepath.Clean(lane.unitPath) || !knownLaunchAgentTarget(loaded.program, bin, lane)) {
		return false, errors.New("the loaded launch agent is not the installed OpenBox lane")
	}
	migrateFile := filepath.Clean(def.executable()) != bin
	migrateJob := loaded.program != "" && filepath.Clean(loaded.program) != bin
	pending, err := laneservice.ReadRestartIntent(intentPath, string(raw))
	if err != nil {
		return false, err
	}
	if !apply && (migrateFile || migrateJob || pending) {
		return true, nil
	}
	if loaded.program == "" && !migrateFile && !pending {
		return false, nil
	}
	disabled, err := launchAgentDisabled(domain, lane.launchdLabel, def.disabled)
	if err != nil {
		return false, err
	}
	active := !disabled && (loaded.pid != 0 || pending || scanner && loaded.starting())
	stopDisabled := disabled && loaded.pid != 0
	if !apply {
		if stopDisabled {
			return true, nil
		}
		if !active {
			return false, nil
		}
		if loaded.pid == 0 {
			return true, nil
		}
		ready, err := checkedLaunchAgentReady(job, loaded, bin, def.argv)
		return !ready, err
	}
	if !startupDeadline.IsZero() && !time.Now().Before(startupDeadline) {
		return true, errStartupLaneDeadline
	}
	defer func() {
		if pending && resultErr == nil {
			resultErr = laneservice.ClearRestartIntent(intentPath)
		}
	}()
	markActive := func(after []byte) error {
		if pending || !active {
			return nil
		}
		if err := laneservice.WriteRestartIntent(intentPath, string(raw), string(after)); err != nil {
			return err
		}
		pending = true
		return nil
	}
	updated := raw
	if migrateFile {
		updated = def.retarget(bin)
		if err := markActive(updated); err != nil {
			return true, err
		}
		if err := replaceLaunchAgent(lane.unitPath, raw, updated, info.Mode().Perm()); err != nil {
			return true, err
		}
	}
	if !migrateJob && !stopDisabled {
		if !active {
			return migrateFile, nil
		}
		if loaded.pid != 0 {
			if ready, err := checkedLaunchAgentReady(job, loaded, bin, def.argv); err != nil || ready {
				return migrateFile, err
			}
		}
		if scanner && !startupDeadline.IsZero() && loaded.program != "" {
			// A current scanner image may still be opening the store before it
			// can listen. Distinguish this from a proven stale image, which
			// still requires a restart after a binary replacement.
			starting := loaded.starting()
			canRestart := false
			if loaded.pid != 0 {
				fileID, current, err := launchAgentImage(loaded.pid, bin)
				if err != nil {
					return true, err
				}
				starting = current || fileID == ""
				canRestart = current
			}
			if starting {
				deadline := startupDeadline
				if canRestart {
					// Leave the second half of the budget for one verified restart.
					now := time.Now()
					deadline = now.Add(startupDeadline.Sub(now) / 2)
				}
				prior := launchAgentJob{runs: loaded.runs}
				err := waitForLaunchAgent(job, lane.unitPath, bin, prior, def.argv, deadline)
				if !canRestart || !errors.Is(err, errLaunchAgentNotReady) || !time.Now().Before(startupDeadline) {
					return true, err
				}
			}
		}
		if err := markActive(updated); err != nil {
			return true, err
		}
		if loaded.program == "" {
			return true, bootstrapActiveLaunchAgent(domain, job, lane, bin, 0, def, startupDeadline)
		}
		disabled, err := launchAgentDisabled(domain, lane.launchdLabel, def.disabled)
		if err != nil || disabled {
			return true, err
		}
		if err := verifyLaunchAgentUnchanged(job, loaded); err != nil {
			return true, err
		}
		return true, kickstartLaunchAgent("-kp", job, lane.unitPath, bin, loaded, def.argv, startupDeadline)
	}
	if err := markActive(updated); err != nil {
		return true, err
	}
	if err := verifyLaunchAgentUnchanged(job, loaded); err != nil {
		return true, errors.Join(err, replaceLaunchAgent(lane.unitPath, updated, raw, info.Mode().Perm()))
	}
	if stopDisabled {
		stillDisabled, err := launchAgentDisabled(domain, lane.launchdLabel, def.disabled)
		if err == nil && !stillDisabled {
			err = errors.New("launch agent enablement changed during reconciliation")
		}
		if err != nil {
			return true, errors.Join(err, replaceLaunchAgent(lane.unitPath, updated, raw, info.Mode().Perm()))
		}
	}
	if err := run("launchctl", "bootout", job); err != nil {
		return true, errors.Join(err, replaceLaunchAgent(lane.unitPath, updated, raw, info.Mode().Perm()))
	}
	if !active {
		// Loading the rewritten definition would also start RunAtLoad jobs.
		// Leave it unloaded until the next login or explicit resume.
		live, err := readLaunchAgentJob(job)
		if err == nil && live.program != "" {
			err = errors.New("launch agent remained loaded after bootout")
		}
		return true, err
	}
	failure := bootstrapActiveLaunchAgent(domain, job, lane, bin, loaded.pid, def, startupDeadline)
	if failure == nil {
		return true, nil
	}
	// Restore the original file, and reload the previous executable only
	// after proving no foreign job took this label in the meantime.
	restoreErr := restoreLaunchAgent(domain, job, lane, def, raw, updated, info.Mode().Perm(), loaded, bin)
	if restoreErr == nil {
		restoreErr = laneservice.ClearRestartIntent(intentPath)
	}
	return true, errors.Join(failure, restoreErr)
}

func replaceLaunchAgent(path string, before, after []byte, mode os.FileMode) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("launch agent type changed during reconciliation")
	}
	live, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(live, before) {
		return errors.New("launch agent changed during reconciliation")
	}
	if bytes.Equal(before, after) {
		return nil
	}
	if err := atomicfile.Write(path, after, mode); err != nil {
		return err
	}
	if live, err = os.ReadFile(path); err != nil || !bytes.Equal(live, after) {
		return errors.New("launch agent updated definition did not match on readback")
	}
	return nil
}

func restoreLaunchAgent(domain, job string, lane laneIdentity, def launchAgentDefinition, raw, updated []byte, mode os.FileMode, prior launchAgentJob, bin string) error {
	live, err := readLaunchAgentJob(job)
	if err != nil {
		return err
	}
	if live.program != "" {
		if filepath.Clean(live.program) != bin || filepath.Clean(live.path) != filepath.Clean(lane.unitPath) {
			return errors.New("launch agent changed during recovery")
		}
		if err := run("launchctl", "bootout", job); err != nil {
			return err
		}
	}
	old := raw
	if filepath.Clean(def.executable()) != filepath.Clean(prior.program) {
		old = def.retarget(prior.program)
	}
	if err := replaceLaunchAgent(lane.unitPath, updated, old, mode); err != nil {
		return err
	}
	if err := bootstrapActiveLaunchAgent(domain, job, lane, prior.program, prior.pid, def, time.Time{}); err != nil {
		return fmt.Errorf("restore previous launch agent: %w", err)
	}
	return nil
}

func verifyLaunchAgentUnchanged(job string, prior launchAgentJob) error {
	live, err := readLaunchAgentJob(job)
	if err != nil {
		return err
	}
	if live != prior {
		return errLaunchAgentChanged
	}
	return nil
}

func checkedLaunchAgentReady(job string, loaded launchAgentJob, bin string, argv []lanePlistString) (bool, error) {
	ready, err := launchAgentReady(loaded.pid, bin, argv)
	if !ready || err != nil {
		return false, err
	}
	if err := verifyLaunchAgentUnchanged(job, loaded); err != nil {
		return false, err
	}
	return true, nil
}

func bootstrapActiveLaunchAgent(domain, job string, lane laneIdentity, bin string, priorPID int, def launchAgentDefinition, startupDeadline time.Time) error {
	deadline := launchAgentDeadline(def.argv, startupDeadline)
	for {
		if err := waitForLaunchdJobAbsent(job, deadline); err != nil {
			return err
		}
		if !startupDeadline.IsZero() && !time.Now().Before(startupDeadline) {
			return errStartupLaneDeadline
		}
		disabled, err := launchAgentDisabled(domain, lane.launchdLabel, def.disabled)
		if err != nil || disabled {
			return err
		}
		err = run("launchctl", "bootstrap", domain, lane.unitPath)
		if err == nil {
			break
		}
		if !launchdBootstrapRetryableAfterStop(err) || !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(launchdJobPollInterval)
	}
	loaded, err := readLaunchAgentJob(job)
	if err != nil {
		return err
	}
	if filepath.Clean(loaded.program) != filepath.Clean(bin) || filepath.Clean(loaded.path) != filepath.Clean(lane.unitPath) {
		return errors.New("reloaded launch agent has a different definition or executable")
	}
	// The old registration was absent before bootstrap. Any reported runs
	// belong to the new registration, including a rejected RunAtLoad attempt.
	if err := launchAgentSigningFailure(loaded, launchAgentJob{}); err != nil {
		return err
	}
	if loaded.pid == 0 && (startupDeadline.IsZero() || def.argv[1].value != "scanner" || !loaded.starting()) {
		disabled, err := launchAgentDisabled(domain, lane.launchdLabel, def.disabled)
		if err != nil || disabled {
			return err
		}
		// An active job may have RunAtLoad disabled. Start it on demand now
		// that the newly loaded definition has been verified.
		return kickstartLaunchAgent("-p", job, lane.unitPath, bin, launchAgentJob{pid: priorPID}, def.argv, startupDeadline)
	}
	return waitForLaunchAgent(job, lane.unitPath, bin, launchAgentJob{pid: priorPID}, def.argv, startupDeadline)
}

func kickstartLaunchAgent(flags, job, unit, bin string, prior launchAgentJob, argv []lanePlistString, startupDeadline time.Time) error {
	if !startupDeadline.IsZero() && !time.Now().Before(startupDeadline) {
		return errStartupLaneDeadline
	}
	if err := run("launchctl", "kickstart", flags, job); err != nil {
		loaded, readErr := readLaunchAgentJob(job)
		if readErr == nil && filepath.Clean(loaded.program) == filepath.Clean(bin) && filepath.Clean(loaded.path) == filepath.Clean(unit) {
			return errors.Join(err, launchAgentSigningFailure(loaded, prior))
		}
		return err
	}
	return waitForLaunchAgent(job, unit, bin, prior, argv, startupDeadline)
}

func launchAgentSigningFailure(loaded, prior launchAgentJob) error {
	// A running job may still report a code-signing rejection from a previous
	// attempt. Attribute it to this restart only after launchd ran it again.
	if loaded.pid == 0 && loaded.runs > prior.runs && loaded.lastExit == "OS_REASON_CODESIGNING" {
		return errors.New("macOS rejected the OpenBox background service at launch (code signature). Check the executable’s signing identity against the service’s launch requirements before retrying")
	}
	return nil
}

func launchAgentDeadline(argv []lanePlistString, startupDeadline time.Time) time.Time {
	deadline := time.Now().Add(gatewayReadyTimeout)
	if !startupDeadline.IsZero() && (len(argv) > 1 && argv[1].value == "scanner" || startupDeadline.Before(deadline)) {
		return startupDeadline
	}
	return deadline
}

func waitForLaunchAgent(job, unit, bin string, prior launchAgentJob, argv []lanePlistString, startupDeadline time.Time) error {
	deadline := launchAgentDeadline(argv, startupDeadline)
	for {
		if !startupDeadline.IsZero() && !time.Now().Before(deadline) {
			return errLaunchAgentNotReady
		}
		loaded, err := readLaunchAgentJob(job)
		if err != nil {
			return err
		}
		if loaded.program != "" && (filepath.Clean(loaded.program) != filepath.Clean(bin) || filepath.Clean(loaded.path) != filepath.Clean(unit)) {
			return errors.New("reloaded launch agent has a different definition or executable")
		}
		if loaded.pid != 0 && loaded.pid != prior.pid {
			ready, err := checkedLaunchAgentReady(job, loaded, bin, argv)
			// launchd can publish a new PID or state as a scanner comes up.
			// Re-observe the owned definition before accepting any listener.
			transient := !startupDeadline.IsZero() && errors.Is(err, errLaunchAgentChanged)
			if ready || (err != nil && !transient) {
				return err
			}
		}
		if err := launchAgentSigningFailure(loaded, prior); err != nil {
			return err
		}
		if remaining := time.Until(deadline); remaining > 0 {
			if remaining > 100*time.Millisecond {
				remaining = 100 * time.Millisecond
			}
			time.Sleep(remaining)
		} else {
			return errLaunchAgentNotReady
		}
	}
}

// launchAgentReady compares the executable vnode, not merely the printed path.
// An atomic executable replacement can leave that pathname in launchctl while
// the process is still running the previous file. Check its own listener too.
var launchAgentReady = func(pid int, bin string, argv []lanePlistString) (bool, error) {
	fileID, matches, err := launchAgentImage(pid, bin)
	if err != nil || !matches {
		return false, err
	}
	listening, err := launchAgentOwnsListener(strconv.Itoa(pid), argv)
	if err != nil || !listening {
		return false, err
	}
	currentID, err := readSupervisor("/usr/bin/stat", "-f", "%d %i", bin)
	if err != nil {
		return false, err
	}
	if currentID != fileID {
		return false, errors.New("the installed executable changed during readback")
	}
	return true, nil
}

func launchAgentImage(pid int, bin string) (string, bool, error) {
	fileID, err := readSupervisor("/usr/bin/stat", "-f", "%d %i", bin)
	if err != nil {
		return "", false, err
	}
	ids := strings.Fields(fileID)
	if len(ids) != 2 {
		return "", false, errors.New("could not read the installed executable file identity")
	}
	dev, err := strconv.ParseUint(ids[0], 10, 64)
	if err != nil {
		return "", false, err
	}
	id := strconv.Itoa(pid)
	image, err := readSupervisor("/usr/sbin/lsof", "-a", "-p", id, "-d", "txt", "-FfDi")
	if err != nil {
		return "", false, nil // A process disappearing during enumeration is not ready.
	}
	device, inode, ok := launchAgentTextIdentity(image)
	if !ok {
		return "", false, nil
	}
	return fileID, device == dev && inode == ids[1], nil
}

func launchAgentOwnsListener(id string, argv []lanePlistString) (bool, error) {
	for i := 2; i < len(argv); i++ {
		flag, value, set := strings.Cut(argv[i].value, "=")
		if !set && i+1 < len(argv) {
			value = argv[i+1].value
		}
		switch flag {
		case "--addr", "-addr":
			host, port, err := net.SplitHostPort(value)
			if err != nil || port == "" {
				return false, errors.New("launch agent has an invalid listen address")
			}
			out, err := readSupervisor("/usr/sbin/lsof", "-a", "-p", id, "-nP", "-iTCP:"+port, "-sTCP:LISTEN", "-Fn")
			if err != nil {
				return false, nil
			}
			for line := range strings.Lines(out) {
				address, ok := strings.CutPrefix(strings.TrimSpace(line), "n")
				if !ok {
					continue
				}
				actualHost, actualPort, _ := net.SplitHostPort(address)
				ip := net.ParseIP(actualHost)
				if actualPort == port && (actualHost == host || ip != nil && (ip.Equal(net.ParseIP(host)) || host == "localhost" && ip.IsLoopback())) {
					return true, nil
				}
			}
			return false, nil
		case "--socket", "-socket":
			if argv[1].value == "scanner" {
				return launchAgentOwnsUnixSocket(id, value), nil
			}
		case "--dir", "-dir":
			if argv[1].value == "resources" && filepath.IsAbs(value) {
				return launchAgentOwnsUnixSocket(id, lane.SocketPath(value)), nil
			}
		}
	}
	return false, errors.New("the launch agent does not declare a verifiable listener")
}

func launchAgentOwnsUnixSocket(id, socket string) bool {
	out, err := readSupervisor("/usr/sbin/lsof", "-a", "-p", id, "-U", "-Fn")
	for line := range strings.Lines(out) {
		if path, ok := strings.CutPrefix(strings.TrimSpace(line), "n"); err == nil && ok && filepath.Clean(path) == filepath.Clean(socket) {
			return true
		}
	}
	return false
}

func launchAgentTextIdentity(out string) (device uint64, inode string, ok bool) {
	// The first txt record is the executable. Later txt records include its
	// dynamic loader and libraries, which cannot prove the executable image.
	var text, haveDevice bool
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "f") {
			if text {
				break
			}
			text = line == "ftxt"
		}
		if !text {
			continue
		}
		if value, ok := strings.CutPrefix(line, "D"); ok {
			var err error
			device, err = strconv.ParseUint(value, 0, 64)
			haveDevice = err == nil
		}
		if value, ok := strings.CutPrefix(line, "i"); ok {
			inode = value
		}
	}
	return device, inode, haveDevice && inode != ""
}
