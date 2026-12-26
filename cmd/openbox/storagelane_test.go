package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

type storageScheduleProbe struct {
	scans, purges int
	pending       bool
	onScan        func(context.Context) error
}

func (p *storageScheduleProbe) Reconcile(ctx context.Context) error {
	p.scans++
	if p.onScan != nil {
		return p.onScan(ctx)
	}
	return nil
}
func (p *storageScheduleProbe) ReconcilePending() bool { return p.pending }
func (p *storageScheduleProbe) PurgeContext(ctx context.Context) (storage.PurgeRecord, error) {
	p.purges++
	return storage.PurgeRecord{}, ctx.Err()
}

func TestStorageMaintenanceCadence(t *testing.T) {
	home := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	probe := &storageScheduleProbe{}
	probe.onScan = func(ctx context.Context) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded batch")
		}
		if probe.scans == 1 {
			return errors.New("retry")
		}
		probe.pending = probe.scans == 2
		return nil
	}
	now := time.Now()
	var retry, purge time.Time
	for _, step := range []struct{ minutes, scans, purges int }{{0, 1, 1}, {1, 2, 1}, {2, 3, 1}, {59, 3, 1}, {60, 3, 2}, {62, 4, 2}} {
		retry, purge = storagePass(t.Context(), home, logger, probe, now.Add(time.Duration(step.minutes)*time.Minute), retry, purge)
		if probe.scans != step.scans || probe.purges != step.purges {
			t.Fatalf("minute %d: scans=%d purges=%d", step.minutes, probe.scans, probe.purges)
		}
	}
}

func TestStorageMaintenanceExclusionAndShutdown(t *testing.T) {
	home := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ticks := make(chan time.Time)
	close(ticks)
	second := &storageScheduleProbe{}
	normal := func() bool { return false }
	runStorageSchedule(t.Context(), home, logger, ticks, second, func() bool { return true })
	if second.scans != 0 || second.purges != 0 {
		t.Fatal("pressure did not defer work")
	}
	release, err := lockDesktopTransfer(t.Context(), home, true)
	if err != nil {
		t.Fatal(err)
	}
	runStorageSchedule(t.Context(), home, logger, ticks, second, normal)
	release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := &storageScheduleProbe{onScan: func(batch context.Context) error {
		runStorageSchedule(t.Context(), home, logger, ticks, second, normal)
		cancel()
		return batch.Err()
	}}
	runStorageSchedule(ctx, home, logger, ticks, first, normal)
	if first.scans != 1 || first.purges != 0 || second.scans != 0 || second.purges != 0 {
		t.Fatal("overlapping or canceled work ran")
	}
	runStorageSchedule(t.Context(), home, logger, ticks, second, normal)
	if second.scans != 1 || second.purges != 1 {
		t.Fatal("worker lock not released")
	}
}

func TestStorageWindowsScannerTask(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "custom")
	dir := store.Dir(root)
	spec := laneservice.Scanner(store.SocketPath(dir), dir, false).WithEnv(map[string]string{"OPENBOX_HOME": root})
	if _, err := spec.WriteUnit("windows", home, filepath.Join(home, ".local", "bin", "openbox.exe")); err != nil {
		t.Fatal(err)
	}
	prev := inspectLaneTask
	t.Cleanup(func() { inspectLaneTask = prev })
	task := laneservice.WindowsTaskState{Exists: true, Enabled: true, Running: true}
	inspectLaneTask = func(h, label string) (laneservice.WindowsTaskState, error) {
		if h != home || label != laneservice.ScannerLabel {
			t.Fatal("wrong task")
		}
		return task, nil
	}
	if got := windowsStorageSchedule(home, root); got != "scanner task running. Maintenance runs at startup and hourly" {
		t.Fatal(got)
	}
	task.Enabled = false
	if got := windowsStorageSchedule(home, root); got != "scanner task disabled" {
		t.Fatal(got)
	}
	if got := windowsStorageSchedule(home, home); got == "scanner task disabled" {
		t.Fatal("wrong home accepted")
	}
}

// Exercise the real per-user scheduler only on a disposable hosted runner.
// The task identity includes the temporary profile, not just the account SID.
func TestWindowsStorageSchedulerLifecycle(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("OPENBOX_TEST_WINDOWS_TASK_SCHEDULER") != "1" {
		t.Skip("requires an opt-in Windows scheduler")
	}
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("OPENBOX_TEST_RUNNER_ENVIRONMENT") != "github-hosted" {
		t.Fatal("requires a disposable GitHub-hosted runner")
	}
	// Keep the scanner's AF_UNIX path within the Windows 107-byte limit.
	home, err := os.MkdirTemp(os.Getenv("RUNNER_TEMP"), "obx-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Errorf("remove temporary profile: %v", err)
		}
	})
	root := filepath.Join(home, ".openbox")
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	for _, exe := range []string{"openbox.exe", "openbox-lane.exe"} {
		flags := testBuildLdflags
		if exe == "openbox-lane.exe" {
			flags = strings.Replace(flags, "-ldflags=", "-ldflags=-H=windowsgui ", 1)
		}
		cmd := exec.CommandContext(t.Context(), "go", "build", flags, "-o", filepath.Join(bin, exe), ".")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", exe, err, out)
		}
	}

	dir := store.Dir(root)
	socket := store.SocketPath(dir)
	spec := laneservice.Scanner(socket, dir, false)
	label := spec.Label
	if before, err := laneservice.WindowsTaskStatus(home, label); err != nil || before.Exists {
		t.Fatalf("temporary scanner task must start absent: exists=%t err=%v", before.Exists, err)
	}
	if _, err := spec.WriteUnit("windows", home, filepath.Join(bin, "openbox.exe")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := spec.RemoveUnit("windows", home); err != nil {
			t.Errorf("remove disposable scanner: %v", err)
		}
		if after, err := laneservice.WindowsTaskStatus(home, label); err != nil || after.Exists {
			t.Errorf("scanner task after cleanup: exists=%t err=%v", after.Exists, err)
		}
	})
	st := storage.Open(root)
	if st.LastPurge() != nil {
		t.Fatal("unexpected purge in fresh profile")
	}
	var last time.Time
	for attempt := 1; attempt <= 2; attempt++ {
		start := time.Now()
		err := laneservice.WindowsStartTask(home, label)
		t.Logf("cycle %d: scanner start took %s", attempt, time.Since(start))
		if err != nil {
			t.Fatalf("start %d: %v", attempt, err)
		}
		deadline := time.Now().Add(45 * time.Second)
		for {
			if rec := st.LastPurge(); rec != nil && rec.At.After(last) {
				if rec.Error != "" || rec.Removed != 0 || rec.Bytes != 0 {
					t.Fatalf("start %d: unexpected purge %+v", attempt, rec)
				}
				last = rec.At
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("start %d: no new startup purge, task exit: %v", attempt, laneservice.WindowsTaskExit(home, label, time.Now().Add(5*time.Second)))
			}
			time.Sleep(200 * time.Millisecond)
		}
		// A purge proves maintenance ran. Proving the process and socket identity
		// requires multiple scheduler queries, so use the production startup budget.
		start = time.Now()
		err = laneservice.WindowsScannerReady(home, socket, start.Add(laneReadyCeiling))
		t.Logf("cycle %d: scanner identity check took %s", attempt, time.Since(start))
		if err != nil {
			t.Fatalf("start %d: %v", attempt, err)
		}
		start = time.Now()
		if err := laneservice.WindowsStopTask(home, label); err != nil {
			t.Fatalf("stop %d after %s: %v", attempt, time.Since(start), err)
		}
		stopped, err := laneservice.WindowsTaskStatus(home, label)
		t.Logf("cycle %d: scanner stop and status check took %s", attempt, time.Since(start))
		if err != nil || !stopped.Exists || stopped.Running {
			t.Fatalf("stop %d: exists=%t running=%t err=%v", attempt, stopped.Exists, stopped.Running, err)
		}
	}
}
