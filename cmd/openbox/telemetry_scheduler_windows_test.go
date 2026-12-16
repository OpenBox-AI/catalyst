//go:build windows

package main

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// This opt-in test runs only on a disposable Windows test account. The task
// name includes the hash of a fresh temporary profile. The receiver uses a
// private loopback port and the provider settings are inside that profile.
func TestWindowsTelemetrySchedulerLifecycle(t *testing.T) {
	if os.Getenv("OPENBOX_TEST_WINDOWS_TASK_SCHEDULER") != "1" {
		t.Skip("requires an opt-in disposable Windows scheduler")
	}
	home := filepath.Join(t.TempDir(), "test profile")
	appHome := filepath.Join(home, ".openbox")
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	for _, target := range []struct{ exe, flags string }{
		{"openbox.exe", ""}, {"openbox-lane.exe", "-H=windowsgui"},
	} {
		cmd := exec.Command("go", "build", "-ldflags="+target.flags+" "+testBuildX, "-o", filepath.Join(bin, target.exe), ".")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", target.exe, err, output)
		}
	}

	for name, path := range map[string]string{
		"HOME": home, "USERPROFILE": home, "OPENBOX_HOME": appHome,
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"), "APPDATA": filepath.Join(home, "roaming"),
		"CODEX_HOME": filepath.Join(home, ".codex"), "CLAUDE_CONFIG_DIR": filepath.Join(home, ".claude"),
		"OPENBOX_SESSION_DIR": filepath.Join(appHome, "sessions"), "OPENBOX_HALT_DIR": filepath.Join(appHome, "halt"),
		"OPENBOX_ENFORCEMENT_FILE": filepath.Join(appHome, "enforcement.jsonl"), "OPENBOX_ADVISORY_FILE": filepath.Join(appHome, "advisories.jsonl"),
	} {
		t.Setenv(name, path)
	}
	oldTrace := trace.Dir()
	trace.SetDir(filepath.Join(appHome, "trace"))
	t.Cleanup(func() { trace.SetDir(oldTrace) })
	withRealProbes(t)
	inspect, start, stop, capture := inspectLaneTask, startLaneTask, stopLaneTask, captureLaneTask
	install, uninstall, probe := installLaneUnitFn, uninstallLaneUnitFn, probeWindowsTelemetry
	t.Cleanup(func() {
		inspectLaneTask, startLaneTask, stopLaneTask, captureLaneTask = inspect, start, stop, capture
		installLaneUnitFn, uninstallLaneUnitFn, probeWindowsTelemetry = install, uninstall, probe
	})
	inspectLaneTask, startLaneTask, stopLaneTask, captureLaneTask = laneservice.WindowsTaskStatus, startWindowsLane, stopWindowsLane, captureWindowsLane
	installLaneUnitFn, uninstallLaneUnitFn = laneservice.Spec.Reinstall, laneservice.Spec.Uninstall

	label := laneservice.TelemetryLabel
	if before, err := inspectLaneTask(home, label); err != nil || before.Exists {
		t.Fatalf("temporary task must start absent: exists=%t err=%v", before.Exists, err)
	}
	t.Cleanup(func() {
		if err := laneservice.WindowsRemoveTask(home, label); err != nil {
			t.Errorf("remove disposable task: %v", err)
		}
	})

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	id, err := setuptransaction.Begin(appHome, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := setuptransaction.Path(appHome, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(setuptransaction.Env, journal)
	config := providers.CodexConfigTOMLPath()
	acknowledged := false
	probeWindowsTelemetry = func(endpoint string) error {
		if endpoint != addr || providers.HasOwnedCodexOtel(config) {
			t.Fatal("setup must prove the disposable receiver before publishing its endpoint")
		}
		err := verifyWindowsTelemetry(endpoint)
		acknowledged = err == nil
		return err
	}
	a, _, _ := testApp(map[string]string{"HOME": home, "OPENBOX_HOME": appHome})
	if _, err := a.setupCodexTelemetry(home, addr, false); err != nil {
		t.Fatal(err)
	}
	registered, err := inspectLaneTask(home, label)
	if err != nil || !registered.Exists || !registered.Enabled || !registered.Running {
		t.Fatalf("registered receiver: exists=%t enabled=%t running=%t err=%v", registered.Exists, registered.Enabled, registered.Running, err)
	}
	raw, err := os.ReadFile(config)
	if err != nil || !acknowledged || !providers.HasOwnedCodexOtel(config) || !strings.Contains(string(raw), "http://"+addr+"/v1/logs") {
		t.Fatalf("provider endpoint was not published after OTLP readiness: %v", err)
	}

	for i := 0; i < 2; i++ {
		if err := a.rollbackSetup(journal); err != nil {
			t.Fatalf("recover interrupted setup: %v", err)
		}
	}
	if after, err := inspectLaneTask(home, label); err != nil || after.Exists {
		t.Fatalf("recovery left a registered task: exists=%t err=%v", after.Exists, err)
	}
	if !waitForPortFreeFn(addr, 5*time.Second) {
		t.Fatal("recovery left the receiver listening")
	}
	for _, path := range []string{config, laneservice.WindowsTaskPath(home, label)} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("recovery left a setup file: %s (%v)", filepath.Base(path), err)
		}
	}
}
