package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestWindowsScannerTaskLogsStartupErrors(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("uses the Windows lane runner")
	}
	profile := t.TempDir()
	t.Setenv("OPENBOX_HOME", filepath.Join(profile, ".openbox"))
	t.Setenv("HOME", profile)
	t.Setenv("USERPROFILE", profile)
	t.Setenv("OPENBOX_TRACE_DIR", filepath.Join(profile, "trace"))
	oldTrace := trace.Dir()
	t.Cleanup(func() { trace.SetDir(oldTrace) })

	// A file in place of the safety directory makes the real daemon fail
	// before it opens a socket. That diagnostic belongs in the scheduled log.
	dir := filepath.Join(profile, "expected-safety-dir")
	writeFile(t, dir, "fixture")
	spec := laneservice.Scanner(filepath.Join(profile, "scanner.sock"), dir, false)
	if _, err := spec.WriteUnit("windows", profile, filepath.Join(profile, ".local", "bin", "openbox.exe")); err != nil {
		t.Fatal(err)
	}
	a, _, _ := testApp(nil)
	if code := a.runWindowsLane([]string{"--config", spec.UnitPath("windows", profile)}); code != exitError {
		t.Fatalf("exit code %d, want %d", code, exitError)
	}
	data, err := os.ReadFile(spec.LogPath(profile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "Starting ai.openbox.scanner") || !strings.Contains(string(data), dir) {
		t.Fatalf("scheduled log lacks scanner startup details: %s", data)
	}
}

func fakeWindowsSupervisor(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		return
	}

	inspect, start, stop, capture, probe := inspectLaneTask, startLaneTask, stopLaneTask, captureLaneTask, probeWindowsTelemetry
	t.Cleanup(func() {
		inspectLaneTask, startLaneTask, stopLaneTask, captureLaneTask, probeWindowsTelemetry = inspect, start, stop, capture, probe
	})
	tasks := map[string]laneservice.WindowsTaskState{}
	inspectLaneTask = func(home, label string) (laneservice.WindowsTaskState, error) {
		return tasks[laneservice.WindowsTaskPath(home, label)], nil
	}
	captureLaneTask = func(laneIdentity) error { return nil }
	startLaneTask = func(id laneIdentity) error {
		tasks[id.unitPath] = laneservice.WindowsTaskState{Exists: true, Enabled: true, Running: true}
		return nil
	}
	stopLaneTask = func(id laneIdentity) error {
		state := tasks[id.unitPath]
		state.Running = false
		tasks[id.unitPath] = state
		return nil
	}
	probeWindowsTelemetry = func(string) error { return nil }
}

func TestWindowsTelemetryReadiness(t *testing.T) {
	addr := freeLoopbackAddr(t)
	receiver, err := telemetry.New(telemetry.Config{Addr: addr})
	if err != nil {
		t.Fatal(err)
	}
	if err := receiver.StartStandalone(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := receiver.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if err := verifyWindowsTelemetry(addr); err != nil {
		t.Fatal(err)
	}
	wrong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("listening"))
	}))
	defer wrong.Close()
	if err := verifyWindowsTelemetry(strings.TrimPrefix(wrong.URL, "http://")); err == nil {
		t.Fatal("an unrelated HTTP listener passed telemetry verification")
	}
}

func TestEarlierWindowsSetupRecovery(t *testing.T) {
	for _, scenario := range []string{"fresh task", "task already gone", "definition changed", "previously registered", "newer registration", "wrong descriptor"} {
		t.Run(scenario, func(t *testing.T) {
			profile := t.TempDir()
			root := filepath.Join(profile, ".openbox")
			path := laneservice.WindowsTaskPath(profile, laneservice.ScannerLabel)
			id, err := setuptransaction.Begin(root, os.Getpid(), nil)
			if err != nil {
				t.Fatal(err)
			}
			dir, _ := setuptransaction.Path(root, id)
			t.Setenv(setuptransaction.Env, dir)
			svc := setuptransaction.Service{Path: path, Label: laneservice.ScannerLabel, Unit: "openbox-scanner.service", Registered: new(scenario == "previously registered")}
			if scenario == "wrong descriptor" {
				svc.Path = filepath.Join(profile, "other.json")
			}
			if err := setuptransaction.CaptureService(svc); err != nil {
				t.Fatal(err)
			}
			if err := setuptransaction.Record(dir, path, []byte("attempt"), 0600, false); err != nil {
				t.Fatal(err)
			}
			writeFile(t, path, "attempt")
			list, inspect := listEarlierSetupTasks, inspectLaneTask
			t.Cleanup(func() { listEarlierSetupTasks, inspectLaneTask = list, inspect })
			inspectLaneTask = func(home, label string) (laneservice.WindowsTaskState, error) {
				if home != profile || label != svc.Label {
					t.Fatal("inspected a different service")
				}
				return laneservice.WindowsTaskState{Exists: scenario == "newer registration"}, nil
			}
			registered := scenario != "task already gone"
			listEarlierSetupTasks = func(home string) ([]uninstallTask, error) {
				if home != profile {
					t.Fatal("inspected a different profile")
				}
				tasks := []uninstallTask{{lane: "telemetry", remove: func() error { t.Fatal("removed another lane"); return nil }}}
				if registered {
					tasks = append(tasks, uninstallTask{lane: "scanner", path: "earlier scanner", remove: func() error {
						if scenario == "definition changed" {
							return errors.New("definition changed")
						}
						registered = false
						return nil
					}})
				}
				return tasks, nil
			}
			if err := checkEarlierWindowsSetup(profile); err == nil {
				t.Fatal("setup would overwrite a descriptor still used by an earlier task")
			}
			a, _, _ := testApp(map[string]string{"HOME": profile})
			err = a.rollbackSetup(dir)
			if scenario == "fresh task" || scenario == "task already gone" {
				if err != nil || registered || exists(path) {
					t.Fatalf("fresh install was not cleaned up: registered=%t err=%v", registered, err)
				}
				if err := a.rollbackSetup(dir); err != nil {
					t.Fatalf("retry after verified cleanup: %v", err)
				}
				return
			}
			if err == nil || !registered || !exists(path) {
				t.Fatalf("unsafe recovery: registered=%t err=%v", registered, err)
			}
		})
	}
}
