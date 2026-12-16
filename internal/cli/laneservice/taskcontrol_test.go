package laneservice

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func taskXML(home, label, name, sid string) string {
	return taskXMLForExecutable(home, label, name, sid, windowsStableExecutable(home))
}

func taskHarness(t *testing.T) (string, string, string, *WindowsTaskState, *[]taskRequest) {
	t.Helper()
	home := t.TempDir()
	sid := "S-1-5-21-1000"
	label := ScannerLabel
	name := windowsTaskName(sid, home, label)
	state := &WindowsTaskState{Name: name}
	calls := &[]taskRequest{}
	oldSID, oldRun := taskAccountSID, runTaskRequest
	t.Cleanup(func() { taskAccountSID = oldSID; runTaskRequest = oldRun })
	taskAccountSID = func() (string, error) { return sid, nil }
	runTaskRequest = func(ctx context.Context, r taskRequest) (taskResponse, error) {
		*calls = append(*calls, r)
		switch r.Op {
		case "query":
			return taskResponse{WindowsTaskState: *state}, nil
		case "prepare":
			return taskResponse{WindowsTaskState: WindowsTaskState{Name: name, XML: r.XML}}, nil
		default:
			if r.ExpectedExists != state.Exists || (state.Exists && r.ExpectedXML != state.XML) {
				return taskResponse{}, errors.New("concurrent task edit")
			}
			switch r.Op {
			case "stop":
				state.Enabled = false
				state.Running = false
			case "delete":
				*state = WindowsTaskState{Name: name}
			case "register", "resume", "restart", "upgrade":
				*state = WindowsTaskState{Name: name, Exists: true, XML: r.XML, Enabled: r.Enabled, Running: r.Running}
			default:
				return taskResponse{}, errors.New("unexpected operation")
			}
			return taskResponse{WindowsTaskState: *state}, nil
		}
	}
	return home, label, sid, state, calls
}

func TestWindowsTaskXMLRejectsForeignActionsAndPrincipals(t *testing.T) {
	home := t.TempDir()
	sid := "S-1-5-21-100"
	label := ScannerLabel
	name := windowsTaskName(sid, home, label)
	body := taskXML(home, label, name, sid)
	if err := validateTaskXML(body, home, label, name, sid); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(body, "LeastPrivilege", "HighestAvailable", 1),
		strings.Replace(body, "InteractiveToken", "Password", 1),
		strings.Replace(body, windowsStableExecutable(home), filepath.Join(home, "other.exe"), 1),
		strings.Replace(body, "</Actions>", "<ComHandler><ClassId>foreign</ClassId></ComHandler></Actions>", 1),
		strings.Replace(body, "</Triggers>", "<BootTrigger/></Triggers>", 1),
		strings.Replace(body, taskMarker(name), "someone else's task", 1),
		strings.Replace(body, "lane-run --config", "cmd /c", 1),
	} {
		if err := validateTaskXML(bad, home, label, name, sid); err == nil {
			t.Fatal("foreign task accepted")
		}
	}
}

func TestWindowsRecoveryStopsOnlyRecordedTask(t *testing.T) {
	home, label, sid, state, calls := taskHarness(t)
	original := taskXML(home, label, state.Name, sid)
	*state = WindowsTaskState{Name: state.Name, Exists: true, XML: original, Enabled: true, Running: true}
	prior := *state
	changed := strings.Replace(original, "<Priority>7</Priority>", "<Priority>6</Priority>", 1)
	state.XML = changed
	if err := WindowsStopTaskForRecovery(home, label, prior, []string{original}); err == nil {
		t.Fatal("concurrent task definition was stopped")
	}
	for _, r := range *calls {
		if r.Op != "query" {
			t.Fatalf("unexpected mutation %s", r.Op)
		}
	}
	if !state.Running {
		t.Fatal("foreign task stopped")
	}
	if err := WindowsStopTaskForRecovery(home, label, prior, []string{changed}); err != nil {
		t.Fatal(err)
	}
	if state.Running || state.Enabled {
		t.Fatal("recovery did not quiesce and disable")
	}
	if err := WindowsRestoreTask(home, label, prior, []string{changed}); err != nil {
		t.Fatal(err)
	}
	if !state.Running || !state.Enabled || state.XML != original {
		t.Fatal("prior operating state/definition not restored")
	}
}

func TestWindowsRecoveryPreservesDisabledStoppedTask(t *testing.T) {
	home, label, sid, state, _ := taskHarness(t)
	body := taskXML(home, label, state.Name, sid)
	prior := WindowsTaskState{Name: state.Name, Exists: true, XML: body, Enabled: false, Running: false}
	*state = WindowsTaskState{Name: state.Name, Exists: true, XML: body, Enabled: true, Running: true}
	if err := WindowsRestoreTask(home, label, prior, []string{body}); err != nil {
		t.Fatal(err)
	}
	if state.Enabled || state.Running {
		t.Fatal("restoration unexpectedly enabled prior task")
	}
}

func TestWindowsRecoveryDeletesOnlyAttemptTaskAndIsRetryable(t *testing.T) {
	home, label, sid, state, _ := taskHarness(t)
	prior := *state
	body := taskXML(home, label, state.Name, sid)
	*state = WindowsTaskState{Name: state.Name, Exists: true, XML: body, Enabled: true, Running: true}
	for i := 0; i < 2; i++ {
		if err := WindowsRestoreTask(home, label, prior, []string{body}); err != nil {
			t.Fatal(err)
		}
	}
	if state.Exists {
		t.Fatal("attempt task retained")
	}
}

func TestWindowsRecoveryIgnoresOnlyOperationalEnabled(t *testing.T) {
	h := t.TempDir()
	name := windowsTaskName("S-1-5-21-1", h, ScannerLabel)
	a := taskXML(h, ScannerLabel, name, "S-1-5-21-1")
	b := strings.Replace(a, "<AllowStartOnDemand>true</AllowStartOnDemand><Enabled>true</Enabled>", "<AllowStartOnDemand>true</AllowStartOnDemand><Enabled>false</Enabled>", 1)
	if !equivalentTaskXML(a, b) {
		t.Fatal("quiescing enabled change incorrectly conflicts")
	}
	c := strings.Replace(a, "<LogonTrigger><Enabled>true</Enabled>", "<LogonTrigger><Enabled>false</Enabled>", 1)
	if equivalentTaskXML(a, c) {
		t.Fatal("user trigger edit ignored")
	}
}

func TestWindowsTaskQueryFailureFailsClosed(t *testing.T) {
	home, label, _, _, calls := taskHarness(t)
	runTaskRequest = func(context.Context, taskRequest) (taskResponse, error) {
		return taskResponse{}, errors.New("access denied")
	}
	if _, err := WindowsSnapshotTask(home, label); err == nil {
		t.Fatal("query failure treated as absence")
	}
	if err := WindowsRemoveTask(home, label); err == nil {
		t.Fatal("delete ignored query failure")
	}
	if len(*calls) != 0 {
		t.Fatal("unexpected operation")
	}
}

func TestWindowsSetupRequiresWriteAheadDefinition(t *testing.T) {
	home, label, sid, state, _ := taskHarness(t)
	prior := *state
	body := taskXML(home, label, state.Name, sid)
	if err := WindowsStartTaskForSetup(home, label, prior, nil, body); err == nil {
		t.Fatal("unrecorded task started")
	}
	if err := WindowsStartTaskForSetup(home, label, prior, []string{body}, body); err != nil {
		t.Fatal(err)
	}
	if !state.Enabled || !state.Running {
		t.Fatal("task not started")
	}
}

func TestWindowsTaskMutationCarriesObservedVersion(t *testing.T) {
	home, label, sid, state, _ := taskHarness(t)
	body := taskXML(home, label, state.Name, sid)
	*state = WindowsTaskState{Name: state.Name, Exists: true, XML: body, Enabled: true, Running: true}
	base := runTaskRequest
	runTaskRequest = func(ctx context.Context, r taskRequest) (taskResponse, error) {
		if r.Op == "stop" {
			state.XML = strings.Replace(body, "<Priority>7</Priority>", "<Priority>6</Priority>", 1)
		}
		return base(ctx, r)
	}
	if err := WindowsStopTask(home, label); err == nil {
		t.Fatal("mutation did not compare queried version")
	}
	if !state.Running {
		t.Fatal("concurrently changed task stopped")
	}
}

func TestWindowsTaskRestorationRequiresObservedResult(t *testing.T) {
	home, label, sid, state, _ := taskHarness(t)
	body := taskXML(home, label, state.Name, sid)
	prior := WindowsTaskState{Name: state.Name, Exists: true, XML: body, Enabled: false, Running: false}
	*state = WindowsTaskState{Name: state.Name, Exists: true, XML: body, Enabled: true, Running: true}
	base := runTaskRequest
	runTaskRequest = func(ctx context.Context, r taskRequest) (taskResponse, error) {
		out, err := base(ctx, r)
		if r.Op == "register" {
			out.Enabled = true
		}
		return out, err
	}
	if err := WindowsRestoreTask(home, label, prior, []string{body}); err == nil {
		t.Fatal("incorrect restored state reported as success")
	}
}

func TestWindowsTaskMissingRuntimeAndDescriptorDoNotPreventRemoval(t *testing.T) {
	home, label, sid, state, _ := taskHarness(t)
	body := taskXML(home, label, state.Name, sid)
	*state = WindowsTaskState{Name: state.Name, Exists: true, XML: body, Enabled: true, Running: true}
	svc, err := newWindowsTaskService(Spec{Label: label}, home, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = svc.Uninstall(); err != nil {
		t.Fatal(err)
	}
	if state.Exists {
		t.Fatal("task was not removed")
	}
	if err = svc.Uninstall(); err != nil {
		t.Fatal("missing descriptor retry failed:", err)
	}
}

func TestWindowsQuiesceCompensationPreservesRunningTask(t *testing.T) {
	home, label, sid, state, calls := taskHarness(t)
	body := taskXML(home, label, state.Name, sid)
	*state = WindowsTaskState{Name: state.Name, Exists: true, XML: body, Enabled: true, Running: true}
	prior := *state
	observed, err := WindowsQuiesceTaskForRecovery(home, label, prior, []string{body})
	if err != nil {
		t.Fatal(err)
	}
	if state.Running || state.Enabled {
		t.Fatal("task was not quiesced")
	}
	if err = WindowsResumeTask(home, label, observed); err != nil {
		t.Fatal(err)
	}
	if !state.Running || !state.Enabled {
		t.Fatal("compensation did not restore operating state")
	}
	if (*calls)[len(*calls)-1].Op != "resume" {
		t.Fatal("compensation replaced the definition")
	}
	state.XML = strings.Replace(body, "<Priority>7</Priority>", "<Priority>6</Priority>", 1)
	if err = WindowsResumeTask(home, label, observed); err == nil {
		t.Fatal("edited task was resumed")
	}
}

func TestWindowsQuiesceReturnsStateAfterPartialStopFailure(t *testing.T) {
	home, label, sid, state, _ := taskHarness(t)
	body := taskXML(home, label, state.Name, sid)
	*state = WindowsTaskState{Name: state.Name, Exists: true, XML: body, Enabled: true, Running: true}
	prior := *state
	base := runTaskRequest
	runTaskRequest = func(ctx context.Context, r taskRequest) (taskResponse, error) {
		if r.Op == "stop" {
			state.Enabled = false
			return taskResponse{}, errors.New("stop failed")
		}
		return base(ctx, r)
	}
	observed, err := WindowsQuiesceTaskForRecovery(home, label, prior, []string{body})
	if err == nil || !observed.Running || !observed.Enabled || !observed.Exists {
		t.Fatal("lost pre-stop compensation state")
	}
	if err = WindowsResumeTask(home, label, observed); err != nil {
		t.Fatal(err)
	}
	if !state.Enabled || !state.Running {
		t.Fatal("partial quiesce was not compensated")
	}
}

func TestWindowsRecoveryAcceptsSchedulerPrincipalRepresentation(t *testing.T) {
	home, label, sid, state, calls := taskHarness(t)
	prior := *state
	original := taskXML(home, label, state.Name, sid)
	oldLookup := lookupTaskSID
	t.Cleanup(func() { lookupTaskSID = oldLookup })
	lookupTaskSID = func(account string) string {
		if account == `MACHINE\Example` {
			return sid
		}
		return ""
	}
	registered := strings.NewReplacer(
		sid, `MACHINE\Example`,
		`id="Owner"`, `id="Author"`,
		`Context="Owner"`, `Context="Author"`,
		"<LogonType>InteractiveToken</LogonType>", "",
		"<RunLevel>LeastPrivilege</RunLevel>", "",
	).Replace(original)
	*state = WindowsTaskState{Name: state.Name, Exists: true, XML: registered, Enabled: true, Running: true}

	if err := WindowsStopTaskForRecovery(home, label, prior, []string{original}); err != nil {
		t.Fatal(err)
	}
	for _, call := range *calls {
		if call.Op == "stop" && call.ExpectedXML != registered {
			t.Fatal("the mutation must compare the raw registered XML")
		}
	}
	if err := WindowsRestoreTask(home, label, prior, []string{original}); err != nil || state.Exists {
		t.Fatalf("recovery did not delete the attempt's task: state=%+v error=%v", *state, err)
	}

	for _, bad := range []string{
		strings.Replace(registered, `MACHINE\Example`, `MACHINE\Other`, 1),
		strings.Replace(registered, `Context="Author"`, `Context="Other"`, 1),
		strings.Replace(registered, "</Principal>", "<RunLevel>HighestAvailable</RunLevel></Principal>", 1),
		strings.Replace(registered, "</Principal>", "<GroupId>S-1-5-32-544</GroupId></Principal>", 1),
		strings.Replace(registered, "</Principal>", "<LogonType>S4U</LogonType></Principal>", 1),
	} {
		if validateTaskXML(bad, home, label, state.Name, sid) == nil {
			t.Error("changed account, privileges or context passed ownership validation")
		}
		if equivalentTaskXML(original, bad) {
			t.Error("changed account, privileges or context matched the journal")
		}
	}
}

func TestWindowsTaskDefinitionUsesPackagedWindowlessRuntime(t *testing.T) {
	home, label, sid, state, _ := taskHarness(t)
	if _, err := (Spec{Label: label, Args: []Arg{Literal("scanner")}}).WriteUnit("windows", home, windowsStableExecutable(home)); err != nil {
		t.Fatal(err)
	}
	legacy, err := WindowsTaskDefinition(home, label)
	if err != nil {
		t.Fatal(err)
	}
	exe := windowsLaneExecutable(home)
	if err := os.MkdirAll(filepath.Dir(exe), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("test companion"), 0700); err != nil {
		t.Fatal(err)
	}
	current, err := WindowsTaskDefinition(home, label)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(current, "<Command>"+xmlEscape(exe)+"</Command>") || equivalentTaskXML(legacy, current) {
		t.Fatal("the windowless task action must differ from the original console action")
	}
	if err := validateTaskXML(legacy, home, label, state.Name, sid); err != nil {
		t.Fatalf("old definition must remain recoverable: %v", err)
	}
}

func TestWindowsDesktopRestartPreservesOwnedDefinitionAndStoppedState(t *testing.T) {
	home, label, sid, state, calls := taskHarness(t)
	if err := WindowsRestartExistingTask(home, label); err != nil || len(*calls) != 1 {
		t.Fatalf("missing task: calls=%v, err=%v", *calls, err)
	}
	original := taskXML(home, label, state.Name, sid)
	for _, enabled := range []bool{false, true} {
		*state = WindowsTaskState{Name: state.Name, Exists: true, XML: original, Enabled: enabled}
		*calls = nil
		if err := WindowsRestartExistingTask(home, label); err != nil || len(*calls) != 1 || state.Enabled != enabled || state.Running || state.XML != original {
			t.Fatalf("stopped task: state=%+v, calls=%v, err=%v", state, *calls, err)
		}
	}
}

func TestWindowsDesktopMigratesLegacyTaskWithoutChangingItsSettings(t *testing.T) {
	home, label, sid, state, calls := taskHarness(t)
	old := windowsStableExecutable(home)
	bin := windowsLaneExecutable(home)
	if err := os.MkdirAll(filepath.Dir(bin), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("new runtime"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := (Spec{Label: label, Args: []Arg{Literal("scanner"), Literal("--socket"), Value(`\\.\pipe\test-openbox-scanner`)}}).WriteUnit("windows", home, old); err != nil {
		t.Fatal(err)
	}
	base := strings.Replace(taskXML(home, label, state.Name, sid), "<Priority>7</Priority>", "<Priority>5</Priority>", 1)
	for _, enabled := range []bool{false, true} {
		*state = WindowsTaskState{Name: state.Name, Exists: true, Enabled: enabled, XML: base}
		*calls = nil
		if needed, err := WindowsTaskNeedsReconcile(home, label); err != nil || !needed || len(*calls) != 1 {
			t.Fatalf("inspection=%t calls=%v error=%v", needed, *calls, err)
		}
		if err := WindowsRestartExistingTask(home, label); err != nil {
			t.Fatal(err)
		}
		if state.XML != strings.Replace(base, xmlEscape(old), xmlEscape(bin), 1) || state.Enabled != enabled || state.Running {
			t.Fatalf("migration modified operating state or settings: %+v", state)
		}
		if needed, err := WindowsTaskNeedsReconcile(home, label); err != nil || needed {
			t.Fatalf("second inspection=%t error=%v", needed, err)
		}
	}
}

func TestWindowsDesktopRestartsStaleActiveTaskAndProvesFreshProcess(t *testing.T) {
	home, label, sid, state, calls := taskHarness(t)
	bin := windowsStableExecutable(home)
	if _, err := (Spec{Label: label, Args: []Arg{Literal("scanner"), Literal("--socket"), Value(`\\.\pipe\test-openbox-scanner`)}}).WriteUnit("windows", home, bin); err != nil {
		t.Fatal(err)
	}
	*state = WindowsTaskState{Name: state.Name, Exists: true, Enabled: true, Running: true, XML: taskXML(home, label, state.Name, sid)}
	old := runTaskRequest
	ready := false
	runTaskRequest = func(ctx context.Context, req taskRequest) (taskResponse, error) {
		if req.Op == "observe" {
			*calls = append(*calls, req)
			if req.Executable != bin || req.Arguments != WindowsTaskArgs(WindowsTaskPath(home, label)) || req.ExpectedXML != state.XML {
				t.Fatalf("wrong runtime observation: %#v", req)
			}
			pid := uint32(660)
			if ready {
				pid++
			}
			return taskResponse{WindowsTaskState: *state, ProcessID: pid, CurrentImage: ready}, nil
		}
		if req.Op == "restart" {
			ready = true
		}
		return old(ctx, req)
	}
	originalHealthy := windowsScannerHealthy
	t.Cleanup(func() { windowsScannerHealthy = originalHealthy })
	windowsScannerHealthy = func(string, time.Time, uint32) bool { return true }
	if needed, err := WindowsTaskNeedsReconcile(home, label); err != nil || !needed {
		t.Fatalf("check = %t %v", needed, err)
	}
	if err := WindowsRestartExistingTask(home, label); err != nil {
		t.Fatal(err)
	}
	if needed, err := WindowsTaskNeedsReconcile(home, label); err != nil || needed {
		t.Fatalf("second check = %t %v", needed, err)
	}
	var restarts int
	for _, req := range *calls {
		if req.Op == "restart" {
			restarts++
		}
	}
	if restarts != 1 {
		t.Fatalf("got %d task restarts", restarts)
	}
}

func TestWindowsDesktopStartupWaitsForSlowScanner(t *testing.T) {
	for _, tc := range []struct {
		name         string
		currentImage bool
		stalled      bool
		wantRestarts int
	}{
		{name: "already starting", currentImage: true},
		{name: "replacement", wantRestarts: 1},
		{name: "unresponsive", currentImage: true, stalled: true, wantRestarts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				home, label, sid, state, _ := taskHarness(t)
				bin := windowsStableExecutable(home)
				socket := filepath.Join(home, "scanner.sock")
				if _, err := (Spec{Label: label, Args: []Arg{Literal("scanner"), Literal("--socket"), Value(socket)}}).WriteUnit("windows", home, bin); err != nil {
					t.Fatal(err)
				}
				*state = WindowsTaskState{Name: state.Name, Exists: true, Enabled: true, Running: true, XML: taskXML(home, label, state.Name, sid)}
				before := time.Now()
				startupDeadline := before.Add(time.Minute)
				duringStartup := true
				started := before
				currentImage := tc.currentImage
				pid, restarts := uint32(660), 0
				controller := runTaskRequest
				runTaskRequest = func(ctx context.Context, req taskRequest) (taskResponse, error) {
					switch req.Op {
					case "observe":
						if req.ExpectedXML != state.XML || req.Executable != bin {
							t.Fatalf("observed the wrong scanner registration: %v", req.Op)
						}
						if deadline, ok := ctx.Deadline(); duringStartup && (!ok || deadline.After(startupDeadline)) {
							t.Fatalf("scheduler probe exceeded the startup deadline: %v", deadline)
						}
						return taskResponse{WindowsTaskState: *state, ProcessID: pid, CurrentImage: currentImage}, nil
					case "restart":
						restarts++
						pid++
						currentImage = true
						started = time.Now()
					}
					return controller(ctx, req)
				}
				originalHealthy := windowsScannerHealthy
				t.Cleanup(func() { windowsScannerHealthy = originalHealthy })
				windowsScannerHealthy = func(path string, deadline time.Time, _ uint32) bool {
					if path != socket {
						t.Fatalf("probed the wrong scanner socket: %q", path)
					}
					if duringStartup && (deadline.IsZero() || deadline.After(startupDeadline)) {
						t.Fatalf("scanner probe exceeded the startup deadline: %v", deadline)
					}
					return (!tc.stalled || restarts > 0) && time.Since(started) >= 12*time.Second
				}
				if err := WindowsRestartExistingTaskUntil(home, label, startupDeadline); err != nil {
					t.Fatal(err)
				}
				if restarts != tc.wantRestarts || time.Since(started) < 12*time.Second {
					t.Fatalf("restarts=%d, elapsed since scanner start=%v", restarts, time.Since(started))
				}
				duringStartup = false
				if needed, err := WindowsTaskNeedsReconcile(home, label); err != nil || needed {
					t.Fatalf("scanner readiness readback = %t %v", needed, err)
				}
			})
		})
	}
}

func TestWindowsDesktopStopsDisabledRunningTaskWithoutRestartingIt(t *testing.T) {
	home, label, sid, state, calls := taskHarness(t)
	*state = WindowsTaskState{Name: state.Name, Exists: true, Running: true, XML: taskXML(home, label, state.Name, sid)}
	if needed, err := WindowsTaskNeedsReconcile(home, label); err != nil || !needed {
		t.Fatalf("disabled running task needs reconciliation: %t, %v", needed, err)
	}
	if err := WindowsRestartExistingTask(home, label); err != nil {
		t.Fatal(err)
	}
	if state.Enabled || state.Running {
		t.Fatalf("disabled task did not stop: %+v", state)
	}
	if needed, err := WindowsTaskNeedsReconcile(home, label); err != nil || needed {
		t.Fatalf("disabled stopped task still needs reconciliation: %t, %v", needed, err)
	}
	var stops int
	for _, req := range *calls {
		switch req.Op {
		case "stop":
			stops++
		case "query":
		default:
			t.Fatalf("unexpected task operation %q", req.Op)
		}
	}
	if stops != 1 {
		t.Fatalf("got %d stops, want 1", stops)
	}
}

func TestWindowsDesktopRetryPreservesAUserDisable(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		home, label, sid, state, _ := taskHarness(t)
		bin := windowsStableExecutable(home)
		if _, err := (Spec{Label: label, Args: []Arg{Literal("scanner"), Literal("--socket"), Value(filepath.Join(home, "scanner.sock"))}}).WriteUnit("windows", home, bin); err != nil {
			t.Fatal(err)
		}
		*state = WindowsTaskState{Name: state.Name, Exists: true, Enabled: enabled, XML: taskXML(home, label, state.Name, sid)}
		revision, err := windowsTaskRestartRevision(state.XML, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := WriteRestartIntent(RestartIntent(home, label), revision, revision); err != nil {
			t.Fatal(err)
		}
		old := runTaskRequest
		runTaskRequest = func(ctx context.Context, req taskRequest) (taskResponse, error) {
			if req.Op == "observe" {
				return taskResponse{WindowsTaskState: *state, ProcessID: 7, CurrentImage: true}, nil
			}
			return old(ctx, req)
		}
		originalHealthy := windowsScannerHealthy
		t.Cleanup(func() { windowsScannerHealthy = originalHealthy })
		windowsScannerHealthy = func(string, time.Time, uint32) bool { return true }
		if needed, err := WindowsTaskNeedsReconcile(home, label); err != nil || !needed {
			t.Fatalf("interrupted check = %t %v", needed, err)
		}
		if err := WindowsRestartExistingTask(home, label); err != nil {
			t.Fatal(err)
		}
		if state.Enabled != enabled || state.Running != enabled {
			t.Fatalf("wrong retry state: enabled=%t running=%t", state.Enabled, state.Running)
		}
		if needed, err := WindowsTaskNeedsReconcile(home, label); err != nil || needed {
			t.Fatalf("final check = %t %v", needed, err)
		}
	}
}

func TestWindowsDesktopRestoresLegacyRegistrationAfterFailedStart(t *testing.T) {
	home, label, sid, state, _ := taskHarness(t)
	oldBin, newBin := windowsStableExecutable(home), windowsLaneExecutable(home)
	if _, err := (Spec{Label: label, Args: []Arg{Literal("scanner"), Literal("--socket"), Value(filepath.Join(home, "scanner.sock"))}}).WriteUnit("windows", home, oldBin); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(newBin), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newBin, []byte("runtime"), 0600); err != nil {
		t.Fatal(err)
	}
	original := strings.Replace(taskXML(home, label, state.Name, sid), "<Priority>7</Priority>", "<Priority>5</Priority>", 1)
	*state = WindowsTaskState{Name: state.Name, Exists: true, Enabled: true, Running: true, XML: original}
	controller := runTaskRequest
	const dacl = "recorded by scheduler"
	starts := 0
	runTaskRequest = func(ctx context.Context, req taskRequest) (taskResponse, error) {
		if req.Op != "query" && req.ExpectedDACL != dacl {
			t.Fatalf("operation %s was not fenced by the original permissions", req.Op)
		}
		switch req.Op {
		case "observe":
			return taskResponse{WindowsTaskState: *state, DACL: dacl, ProcessID: 99, CurrentImage: req.Executable == oldBin}, nil
		case "upgrade":
			if req.DACL != dacl || !req.StopActive || !req.Enabled {
				t.Fatalf("upgrade did not preserve permissions and state: %+v", req)
			}
		case "restart":
			starts++
			if starts == 1 {
				return taskResponse{}, errors.New("new lane failed to start")
			}
		}
		result, err := controller(ctx, req)
		result.DACL = dacl
		return result, err
	}
	originalHealthy := windowsScannerHealthy
	t.Cleanup(func() { windowsScannerHealthy = originalHealthy })
	windowsScannerHealthy = func(string, time.Time, uint32) bool { return true }
	if err := WindowsRestartExistingTask(home, label); err == nil || !strings.Contains(err.Error(), "new lane failed to start") {
		t.Fatalf("unexpected restart result: %v", err)
	}
	if starts != 2 || !state.Enabled || !state.Running || state.XML != original {
		t.Fatalf("previous registration was not restored: starts=%d, state=%+v", starts, *state)
	}
	if _, err := os.Stat(RestartIntent(home, label)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovered intent was not cleared: %v", err)
	}
}

func TestWindowsCurrentScannerTask(t *testing.T) {
	home, label, sid, state, calls := taskHarness(t)
	bin := windowsStableExecutable(home)
	socket := filepath.Join(home, "scanner.sock")
	spec := Scanner(socket, filepath.Join(home, "safety"), false)
	if _, err := spec.WriteUnit("windows", home, bin); err != nil {
		t.Fatal(err)
	}
	*state = WindowsTaskState{Name: state.Name, Exists: true, Enabled: true, Running: true, XML: taskXML(home, label, state.Name, sid)}
	original := *state
	controller := runTaskRequest
	current, healthy := true, true
	runTaskRequest = func(ctx context.Context, r taskRequest) (taskResponse, error) {
		if r.Op == "observe" {
			if r.ExpectedXML != state.XML || r.Executable != bin {
				t.Fatal("observing unexpected task")
			}
			return taskResponse{WindowsTaskState: *state, ProcessID: 42, CurrentImage: current}, nil
		}
		if r.Op != "query" {
			t.Fatalf("reuse tried to mutate task: %v", r.Op)
		}
		return controller(ctx, r)
	}
	prior := windowsScannerHealthy
	t.Cleanup(func() { windowsScannerHealthy = prior })
	windowsScannerHealthy = func(path string, _ time.Time, pid uint32) bool { return healthy && path == socket && pid == 42 }
	if pid := spec.CurrentWindowsTaskPID(home, bin); pid != 42 {
		t.Fatalf("current PID %d, calls %v", pid, *calls)
	}
	// The Windows descriptor may spell home coordinates with different
	// casing. Arguments and scheduler XML must still match exactly.
	descriptor := WindowsTaskPath(home, label)
	config, err := ReadWindowsTaskConfig(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	config.Home = strings.ToUpper(home)
	config.Executable = strings.ToUpper(bin)
	for key, value := range config.Env {
		config.Env[key] = strings.ToUpper(value)
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(descriptor, data, 0600); err != nil {
		t.Fatal(err)
	}
	if pid := spec.CurrentWindowsTaskPID(home, bin); pid != 42 {
		t.Fatalf("path spelling caused a restart: %d", pid)
	}
	for _, reason := range []string{"xml", "descriptor", "stopped", "disabled", "image", "socket", "argument case", "environment"} {
		t.Run(reason, func(t *testing.T) {
			*state = original
			current, healthy = true, true
			desired := spec
			switch reason {
			case "xml":
				state.XML = taskXMLForExecutable(home, label, state.Name, sid, windowsLaneExecutable(home))
			case "argument case":
				desired = Scanner(strings.ToUpper(socket), filepath.Join(home, "safety"), false)
			case "environment":
				desired = spec.WithEnv(map[string]string{"OPENBOX_HOME": filepath.Join(home, "other")})
			case "descriptor":
				desired = Scanner(filepath.Join(home, "other.sock"), filepath.Join(home, "safety"), false)
			case "stopped":
				state.Running = false
			case "disabled":
				state.Enabled = false
			case "image":
				current = false
			case "socket":
				healthy = false
			}
			if pid := desired.CurrentWindowsTaskPID(home, bin); pid != 0 {
				t.Fatalf("stale task accepted: %d", pid)
			}
		})
	}
}

func TestWindowsTaskExitDuringStartup(t *testing.T) {
	home, label, sid, state, _ := taskHarness(t)
	*state = WindowsTaskState{Name: state.Name, Exists: true, Enabled: true, Running: true, XML: taskXML(home, label, state.Name, sid)}
	deadline := time.Now().Add(time.Second)
	runTaskRequest = func(ctx context.Context, r taskRequest) (taskResponse, error) {
		if d, ok := ctx.Deadline(); !ok || d.After(deadline.Add(time.Millisecond)) {
			t.Fatalf("status exceeded startup budget: %v", d)
		}
		return taskResponse{WindowsTaskState: *state, LastResult: 7}, nil
	}
	if err := WindowsTaskExit(home, label, deadline); err != nil {
		t.Fatal(err)
	}
	state.Running = false
	if err := WindowsTaskExit(home, label, deadline); err == nil || !strings.Contains(err.Error(), "0x00000007") {
		t.Fatalf("lost task exit: %v", err)
	}
}

func TestWindowsScannerStartupRequiresTaskSocketOwner(t *testing.T) {
	home, label, sid, state, _ := taskHarness(t)
	bin := windowsStableExecutable(home)
	socket := filepath.Join(home, "scanner.sock")
	spec := Scanner(socket, home, false)
	if _, err := spec.WriteUnit("windows", home, bin); err != nil {
		t.Fatal(err)
	}
	*state = WindowsTaskState{Name: state.Name, Exists: true, Enabled: true, Running: true, XML: taskXML(home, label, state.Name, sid)}
	deadline := time.Now().Add(5 * time.Second)
	taskPID, peerPID := uint32(90), uint32(91)
	current := true
	var queries, observations, probes int
	runTaskRequest = func(ctx context.Context, r taskRequest) (taskResponse, error) {
		if d, ok := ctx.Deadline(); !ok || d.After(deadline.Add(time.Millisecond)) {
			t.Fatalf("%s exceeded startup budget: %v", r.Op, d)
		}
		switch r.Op {
		case "query":
			queries++
			return taskResponse{WindowsTaskState: *state}, nil
		case "observe":
			observations++
			if r.Executable != bin || r.ExpectedXML != state.XML {
				t.Fatal("unexpected observed process")
			}
			return taskResponse{WindowsTaskState: *state, ProcessID: taskPID, CurrentImage: current}, nil
		default:
			t.Fatalf("unexpected %s", r.Op)
			return taskResponse{}, nil
		}
	}
	old := windowsScannerHealthy
	t.Cleanup(func() { windowsScannerHealthy = old })
	windowsScannerHealthy = func(path string, until time.Time, pid uint32) bool {
		probes++
		if path != socket || until != deadline || pid == 0 || pid != taskPID {
			t.Fatalf("unbound probe: %s %v %v", path, until, pid)
		}
		return pid == peerPID
	}
	if err := WindowsScannerReady(home, socket, deadline); err == nil {
		t.Fatal("accepted a different socket owner")
	}
	taskPID = 0
	if err := WindowsScannerReady(home, socket, deadline); err == nil {
		t.Fatal("accepted unknown task PID")
	}
	taskPID = peerPID
	current = false
	if err := WindowsScannerReady(home, socket, deadline); err == nil {
		t.Fatal("accepted stale image")
	}
	current = true
	if err := WindowsScannerReady(home, socket, deadline); err != nil {
		t.Fatal(err)
	}
	if err := WindowsScannerReady(home, socket, time.Now().Add(-time.Second)); err == nil {
		t.Fatal("accepted expired probe")
	}
	if queries != 4 || observations != 4 || probes != 2 {
		t.Fatalf("queries=%d observations=%d probes=%d", queries, observations, probes)
	}
}
