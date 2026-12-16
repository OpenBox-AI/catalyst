package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
)

const laneReadyCeiling = time.Minute

// Reuse before journal capture. Rollback stops every captured service.
func reuseLane(spec laneservice.Spec, id laneIdentity, bin, socket string, healthy func() bool) bool {
	info, err := os.Lstat(id.unitPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1024*1024 {
		return false
	}
	pid := currentLanePID(spec, id, bin, socket)
	if pid <= 0 || !healthy() {
		return false
	}
	traceUnit(strings.TrimPrefix(spec.Label, "ai.openbox."), "reuse", nil, map[string]any{"unit": id.unitPath, "pid": pid})
	return true
}

var currentLanePID = installedLanePID

func installedLanePID(spec laneservice.Spec, id laneIdentity, bin, socket string) int {
	if runtime.GOOS == "windows" {
		return spec.CurrentWindowsTaskPID(id.homeDir, bin)
	}
	raw, err := os.ReadFile(id.unitPath)
	if err != nil {
		return 0
	}
	switch runtime.GOOS {
	case "darwin":
		if string(raw) != spec.LaunchdPlist(id.homeDir, bin) {
			return 0
		}
		def, err := readLaunchAgent(raw)
		if err != nil {
			return 0
		}
		job := "gui/" + currentUID() + "/" + id.launchdLabel
		loaded, err := readLaunchAgentJob(job)
		if err != nil || loaded.pid == 0 || filepath.Clean(loaded.path) != filepath.Clean(id.unitPath) || filepath.Clean(loaded.program) != filepath.Clean(bin) {
			return 0
		}
		if ready, err := checkedLaunchAgentReady(job, loaded, bin, def.argv); err == nil && ready {
			return loaded.pid
		}
	case "linux":
		if string(raw) == spec.SystemdUnit(bin) {
			return systemdLanePID(id, bin, socket)
		}
	}
	return 0
}

// Match the running executable and the listening socket inode to the same process.
var systemdLanePID = func(id laneIdentity, bin, socket string) int {
	out, err := readSupervisor("systemctl", "--user", "show", "--property=MainPID", "--value", id.systemdUnit)
	pid, parseErr := strconv.Atoi(strings.TrimSpace(out))
	if err != nil || parseErr != nil || pid <= 0 {
		return 0
	}
	root := filepath.Join("/proc", strconv.Itoa(pid))
	live, err := os.Stat(filepath.Join(root, "exe"))
	want, statErr := os.Stat(bin)
	if err != nil || statErr != nil || !os.SameFile(live, want) {
		return 0
	}
	sockets, err := os.ReadFile(filepath.Join(root, "net", "unix"))
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(sockets)) {
		fields := strings.Fields(line)
		if len(fields) < 8 || fields[3] != "00010000" || !strings.HasSuffix(strings.TrimSuffix(line, "\n"), " "+socket) {
			continue
		}
		dir := filepath.Join(root, "fd")
		fds, err := os.ReadDir(dir)
		if err != nil {
			return 0
		}
		for _, fd := range fds {
			if target, err := os.Readlink(filepath.Join(dir, fd.Name())); err == nil && target == "socket:["+fields[6]+"]" {
				return pid
			}
		}
	}
	return 0
}

func waitForLaneReady(id laneIdentity, probe func(time.Duration) error, ceiling time.Duration) error {
	deadline := time.Now().Add(ceiling)
	var last error = context.DeadlineExceeded
	for remaining := time.Until(deadline); remaining > 0; remaining = time.Until(deadline) {
		last = probe(remaining)
		if last == nil {
			return nil
		}
		if id.unitPath != "" && time.Now().Before(deadline) {
			if err := laneStartupExit(id, deadline); err != nil {
				return err
			}
		}
		time.Sleep(min(250*time.Millisecond, time.Until(deadline)))
	}
	return fmt.Errorf("still starting after %s: %w", max(0, ceiling), last)
}

var laneStartupExit = installedLaneStartupExit

func installedLaneStartupExit(id laneIdentity, deadline time.Time) error {
	if runtime.GOOS == "windows" {
		return laneservice.WindowsTaskExit(id.homeDir, id.serviceLabel, deadline)
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	read := func(name string, args ...string) (string, error) {
		var out bytes.Buffer
		err := runSupervisorContext(ctx, name, &out, args...)
		return out.String(), err
	}
	switch runtime.GOOS {
	case "darwin":
		loaded, err := readLaunchAgentJobWith(read, "gui/"+currentUID()+"/"+id.launchdLabel)
		if err == nil {
			return launchAgentStartupExit(loaded)
		}
	case "linux":
		out, err := read("systemctl", "--user", "show", "--property=ActiveState,SubState,Result,ExecMainStatus", id.systemdUnit)
		if err == nil && (strings.Contains(out, "ActiveState=failed") || strings.Contains(out, "SubState=auto-restart") || strings.Contains(out, "ActiveState=inactive")) {
			return fmt.Errorf("systemd service exited (%s)", strings.Join(strings.Fields(out), " "))
		}
	}
	return nil
}

func launchAgentStartupExit(job launchAgentJob) error {
	if job.pid != 0 {
		return nil
	}
	if err := launchAgentSigningFailure(job, launchAgentJob{}); err != nil {
		return err
	}
	if job.lastExit != "" {
		return fmt.Errorf("launch agent exited (%s)", job.lastExit)
	}
	if job.runs > 1 || job.runs > 0 && !job.starting() {
		return fmt.Errorf("launch agent exited after %d run(s)", job.runs)
	}

	return nil
}
