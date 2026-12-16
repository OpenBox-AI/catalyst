package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/gateway"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

func TestUninstallTaskOwnership(t *testing.T) {
	isolateTaskUninstall(t)
	home := os.Getenv("HOME")
	engine := filepath.Join(home, ".local", "bin", "openbox.exe")
	settings := claudeSettingsPath(home)
	tel := laneservice.Telemetry(telemetry.DefaultAddr, settings, true).WithCodexSettings(providers.CodexConfigTOMLPath()).Argv(engine)[1:]
	for _, args := range [][]string{
		tel,
		{"windows-task", "scanner"},
		{"windows-task", "telemetry"},
		laneservice.Gateway(gateway.DefaultAddr, gateway.DefaultUpstream, settings, false).Argv(engine)[1:],
		laneservice.Transport(transport.DefaultAddr, settings, true).WithProviders([]string{"codex", "muse"}).Argv(engine)[1:],
	} {
		lane := args[0]
		if lane == "windows-task" {
			lane = args[1]
		}
		wrapper := args[0] == "windows-task"
		if err := verifyLaneTask(home, lane, true, engine, args, wrapper, wrapper); err != nil {
			t.Fatalf("current account's installed %s action: %v", args[0], err)
		}
	}
	for _, tc := range []struct {
		name, exe string
		owner     bool
		args      []string
	}{
		{"other account", engine, false, tel},
		{"another executable", filepath.Join(home, "OpenBox", "openbox.exe"), true, tel},
		{"other lane", engine, true, []string{"transport"}},
		{"extra argument", engine, true, append(slices.Clone(tel), "--unexpected")},
		{"duplicate option", engine, true, append(slices.Clone(tel), "--addr", telemetry.DefaultAddr)},
		{"other settings", engine, true, laneservice.Telemetry(telemetry.DefaultAddr, filepath.Join(home, "other"), false).Argv(engine)[1:]},
		{"public listener", engine, true, laneservice.Telemetry("0.0.0.0:4318", settings, false).Argv(engine)[1:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := verifyLaneTask(home, "telemetry", tc.owner, tc.exe, tc.args, false, false); err == nil {
				t.Fatal("accepted a different task definition")
			}
		})
	}
	for _, proof := range [][2]bool{{false, true}, {true, false}, {false, false}} {
		if err := verifyLaneTask(home, "scanner", true, engine, []string{"windows-task", "scanner"}, proof[0], proof[1]); err == nil {
			t.Fatalf("accepted a wrapper without its original name and trigger: %v", proof)
		}
	}
	if err := verifyLaneTask(home, "telemetry", true, engine, tel, true, true); err == nil {
		t.Fatal("accepted a different action in an earlier setup task")
	}
}

func isolateTaskUninstall(t *testing.T) string {
	t.Helper()
	profile := t.TempDir()
	t.Setenv("USERPROFILE", profile)
	t.Setenv("APPDATA", filepath.Join(profile, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(profile, "AppData", "Local"))
	return isolateHomeUnbound(t)
}

func TestUninstallRetriesScheduledTasksWithoutDescriptors(t *testing.T) {
	root := isolateTaskUninstall(t)
	descriptor := filepath.Join(root, "tasks", "ai.openbox.telemetry.json")
	writeFile(t, descriptor, "{}")
	cert, _ := transport.CAPaths(root)
	writeFile(t, cert, "test certificate")
	record := activation.RecordPath(os.Getenv("HOME"))
	writeFile(t, record, `{"schema":"openbox.dev-runtime.activation/v1","lanes":{}}`)
	// Both gateway and transport descriptors are already gone. Gateway is
	// still registered and transport is absent. The first telemetry stop fails.
	active := map[string]bool{"gateway": true, "telemetry": true}
	stopDenied := true
	var removed []string
	t.Cleanup(func() { listUninstallTasks = nil })
	listUninstallTasks = func(string) ([]uninstallTask, error) {
		var tasks []uninstallTask
		for _, lane := range []string{"gateway", "telemetry"} {
			if active[lane] {
				tasks = append(tasks, uninstallTask{lane, "ai.openbox." + lane, func() error {
					if lane == "telemetry" && stopDenied {
						return errors.New("stop the registered task failed: Access is denied")
					}
					delete(active, lane)
					removed = append(removed, lane)
					return nil
				}})
			}
		}
		return tasks, nil
	}
	run := func() (int, string) {
		a, out, _ := testApp(nil)
		a.newPrompt = a.machinePrompt
		a.getenv = os.Getenv
		a.stdin = strings.NewReader("{\"confirm\":true}")
		code := a.run([]string{"uninstall", "--purge-home", "--json"})
		return code, out.String()
	}
	code, output := run()
	if code == exitOK || !strings.Contains(output, "lane_cleanup_failed") || !strings.Contains(output, "telemetry: scheduled task ai.openbox.telemetry: stop the registered task failed") {
		t.Fatalf("missing exact machine error (exit %d): %s", code, output)
	}
	if !slices.Equal(removed, []string{"gateway"}) || !exists(descriptor) || !exists(cert) || !exists(record) || strings.Contains(output, "a lane is still routed") {
		t.Fatalf("wrong partial cleanup, removed %v: %s", removed, output)
	}
	stopDenied = false
	if code, output := run(); code != exitOK || exists(root) || exists(record) || !slices.Equal(removed, []string{"gateway", "telemetry"}) {
		t.Fatalf("retry failed, removed %v (exit %d): %s", removed, code, output)
	}
	if code, output := run(); code != exitOK || len(removed) != 2 {
		t.Fatalf("retry of clean machine (exit %d): %s", code, output)
	}
	// A scheduled task alone must also bypass the empty-inventory fast path.
	active["gateway"] = true
	if code, output := run(); code != exitOK || len(active) != 0 {
		t.Fatalf("task with no home was overlooked (exit %d): %s", code, output)
	}
}

func TestUninstallKeepsHomeWhenSchedulerCannotVerifyRemoval(t *testing.T) {
	for _, scenario := range []string{"inventory denied", "verification denied", "task still registered"} {
		t.Run(scenario, func(t *testing.T) {
			root := isolateTaskUninstall(t)
			file := filepath.Join(root, "tasks", "ai.openbox.telemetry.json")
			writeFile(t, file, "{}")
			t.Cleanup(func() { listUninstallTasks = nil })
			reads := 0
			listUninstallTasks = func(string) ([]uninstallTask, error) {
				reads++
				if scenario == "inventory denied" || scenario == "verification denied" && reads == 2 {
					return nil, errors.New("scheduler access denied")
				}
				return []uninstallTask{{"telemetry", "ai.openbox.telemetry", func() error { return nil }}}, nil
			}
			code, output := purgeHomeAttempt(t)
			if code == exitOK || !exists(file) || !strings.Contains(output, "scheduled task") {
				t.Fatalf("unverified cleanup (exit %d): %s", code, output)
			}
		})
	}
}

func TestUninstallRetainsScannerDataUntilTaskIsGone(t *testing.T) {
	root := isolateTaskUninstall(t)
	kept := filepath.Join(root, "safety", "settings.json")
	writeFile(t, kept, "{}")
	defer func() { listUninstallTasks = nil }()
	denied, registered := true, true
	listUninstallTasks = func(string) ([]uninstallTask, error) {
		if !registered {
			return nil, nil
		}
		return []uninstallTask{{"scanner", "ai.openbox.scanner", func() error {
			if denied {
				return errors.New("scanner task is locked")
			}
			registered = false
			return nil
		}}}, nil
	}
	code, out := purgeHomeAttempt(t)
	if code == exitOK || !strings.Contains(out, "scanner task is locked") || !fileExists(kept) {
		t.Fatalf("lost scanner data or diagnosis: %d %s", code, out)
	}
	denied = false
	code, out = purgeHomeAttempt(t)
	if code != exitOK || registered || exists(root) {
		t.Fatalf("retry failed: %d %s", code, out)
	}
}
