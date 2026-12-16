//go:build windows

package laneservice

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// This test never assigns the test runner to a job or installs an OS task.
// The worker subprocess owns its job, just as a setup run does in production.
func TestWindowsWorkerFenceKillsAdapterChild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "child.pid")
	worker := exec.Command(os.Args[0], "-test.run=^TestWindowsWorkerFenceHelper$")
	worker.Env = append(os.Environ(), "OPENBOX_TASK_JOB_TEST=worker", "OPENBOX_TASK_JOB_PID="+path)
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.Process.Kill(); _ = worker.Wait() })
	deadline := time.Now().Add(10 * time.Second)
	var childPID int
	for time.Now().Before(deadline) {
		if body, err := os.ReadFile(path); err == nil {
			childPID, _ = strconv.Atoi(strings.TrimSpace(string(body)))
			if childPID > 0 {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if childPID == 0 {
		t.Fatal("fenced worker did not launch its adapter child")
	}
	child, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(childPID))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(child)
	if err = worker.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if _, err = worker.Process.Wait(); err != nil {
		t.Fatal(err)
	}
	state, err := windows.WaitForSingleObject(child, 5000)
	if err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatalf("adapter survived worker death: wait=%d err=%v", state, err)
	}
}

func TestWindowsWorkerFenceHelper(t *testing.T) {
	switch os.Getenv("OPENBOX_TASK_JOB_TEST") {
	case "worker":
		if err := FenceWindowsSetupWorker(); err != nil {
			t.Fatal(err)
		}
		if err := FenceWindowsSetupWorker(); err != nil {
			t.Fatal(err)
		}
		child := exec.Command(os.Args[0], "-test.run=^TestWindowsWorkerFenceHelper$")
		child.Env = append(os.Environ(), "OPENBOX_TASK_JOB_TEST=adapter")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(os.Getenv("OPENBOX_TASK_JOB_PID"), []byte(strconv.Itoa(child.Process.Pid)), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
	case "adapter":
		time.Sleep(time.Hour)
	}
}

func TestWindowsTaskSchedulerQueryAndPrepare(t *testing.T) {
	// Desktop starts its CLI sidecar without a console. Use that same
	// launch mode while exercising the real scheduler without registering tasks.
	const subprocess = "OPENBOX_TASK_SCHEDULER_TEST"
	if os.Getenv(subprocess) != "1" {
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWindowsTaskSchedulerQueryAndPrepare$", "-test.v")
		child.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
		child.Env = append(os.Environ(), subprocess+"=1")
		if out, err := child.CombinedOutput(); err != nil {
			t.Fatalf("headless scheduler check failed: %v\n%s", err, out)
		}
		return
	}
	// A Unicode home path must survive the adapter's redirected input and output.
	home := filepath.Join(t.TempDir(), "Tëst-测试")
	label := ScannerLabel
	state, err := WindowsSnapshotTask(home, label)
	if err != nil {
		t.Fatal(err)
	}
	if state.Exists || state.Enabled || state.Running {
		t.Fatal("a fresh test home unexpectedly has a scheduled task")
	}
	if _, err := (Spec{Label: label, Args: []Arg{Literal("scanner")}}).WriteUnit("windows", home, windowsStableExecutable(home)); err != nil {
		t.Fatal(err)
	}
	xml, err := WindowsTaskDefinition(home, label)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(xml, "Tëst-测试") {
		t.Fatal("the scheduler definition lost the Unicode path")
	}
}
