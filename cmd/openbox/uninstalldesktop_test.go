package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

func TestDesktopUninstallApprovalRepairOps(t *testing.T) {
	source := filepath.Join(t.TempDir(), "openbox.exe")
	service := activation.AdminOp{Kind: activation.AdminOpInstallApprovalService}
	engine := activation.AdminOp{Kind: activation.AdminOpInstallEngine, Args: map[string]string{"source": source}}
	for _, tc := range []struct {
		name      string
		engineErr error
		want      []activation.AdminOp
		wantErr   error
	}{
		{"stopped service with existing engine", nil, []activation.AdminOp{service}, nil},
		{"setup never installed the engine", &os.PathError{Op: "stat", Path: source, Err: os.ErrNotExist}, []activation.AdminOp{engine, service}, nil},
		{"cannot verify existing engine", os.ErrPermission, nil, os.ErrPermission},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ops, err := uninstallApprovalRepairOps(source, tc.engineErr)
			if !reflect.DeepEqual(ops, tc.want) || !errors.Is(err, tc.wantErr) {
				t.Fatalf("repair operations = %+v, %v; want %+v", ops, err, tc.want)
			}
		})
	}
}

func TestDesktopUninstallRequiresConsentAfterApprovalRepair(t *testing.T) {
	isolateHomeUnbound(t)
	previousOS, previousConsent := lmsGOOS, serviceConsentFn
	t.Cleanup(func() { lmsGOOS, serviceConsentFn = previousOS, previousConsent })
	lmsGOOS = "windows"
	// Use the real client's transport error, as returned by serviceConsent.
	client := approvalClient{exchange: func(approvalRequest) (approvalReply, error) {
		return approvalReply{}, errApprovalServiceNotRunning
	}}
	missing := client.Consent("remove")
	for _, tc := range []struct {
		name      string
		answers   []error
		repairErr error
		wantSteps string
		wantError string
	}{
		{"healthy", []error{nil}, nil, "ask", ""},
		{"repaired and approved", []error{missing, nil}, nil, "ask repair ask", ""},
		{"declined", []error{errNotConfirmed}, nil, "ask", "not_confirmed"},
		{"service refused client", []error{errors.New("unverified client")}, nil, "ask", "confirm_unavailable"},
		{"repair declined", []error{missing}, errNotConfirmed, "ask repair", "not_confirmed"},
		{"repair failed", []error{missing}, os.ErrPermission, "ask repair", "confirm_unavailable"},
		{"declined after repair", []error{missing, errNotConfirmed}, nil, "ask repair ask", "not_confirmed"},
		{"still unavailable after repair", []error{missing, missing}, nil, "ask repair ask", "confirm_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var steps, prompts []string
			serviceConsentFn = func(summary string) error {
				steps = append(steps, "ask")
				prompts = append(prompts, summary)
				if len(prompts) > len(tc.answers) {
					t.Fatal("unexpected extra consent request")
				}
				return tc.answers[len(prompts)-1]
			}
			a, _, _ := testApp(nil)
			a.enterMachineMode()
			a.newPrompt = a.machinePrompt
			a.stdin = strings.NewReader(`{"confirm":true}`)
			proceed, code := a.confirmUninstall(false, func() error {
				steps = append(steps, "repair")
				return tc.repairErr
			})
			if strings.Join(steps, " ") != tc.wantSteps || proceed != (tc.wantError == "") || (code == exitOK) != proceed {
				t.Fatalf("steps %v, proceed %t, exit %d, error %v", steps, proceed, code, a.machineFail)
			}
			if !strings.Contains(prompts[0], "remove OpenBox") || prompts[0] != prompts[len(prompts)-1] {
				t.Fatalf("different uninstall action after repair: %q", prompts)
			}
			if tc.wantError != "" && (a.machineFail == nil || a.machineFail.code != tc.wantError) {
				t.Fatalf("machine error %v, want %s", a.machineFail, tc.wantError)
			}
		})
	}
}

func TestDesktopUninstallRepairHonorsInitialConfirmationAndTarget(t *testing.T) {
	isolateHomeUnbound(t)
	previousOS, previousConsent := lmsGOOS, serviceConsentFn
	t.Cleanup(func() { lmsGOOS, serviceConsentFn = previousOS, previousConsent })
	lmsGOOS = "windows"
	newApp := func(input string, env map[string]string) *app {
		a, _, _ := testApp(env)
		a.enterMachineMode()
		a.newPrompt = a.machinePrompt
		a.stdin = strings.NewReader(input)
		return a
	}
	serviceConsentFn = func(string) error {
		t.Fatal("asked the approval service before the desktop user's confirmation")
		return nil
	}
	noRepair := func() error {
		t.Fatal("requested administrator repair before the desktop user's confirmation")
		return nil
	}
	if ok, _ := newApp(`{"confirm":false}`, nil).confirmUninstall(false, noRepair); ok {
		t.Fatal("a cancelled uninstall proceeded")
	}
	if ok, _ := newApp(`{"confirm":true}`, map[string]string{"CLAUDECODE": "1"}).confirmUninstall(false, noRepair); ok {
		t.Fatal("an uninstall from a governed session proceeded")
	}

	calls := 0
	serviceConsentFn = func(string) error { calls++; return errApprovalServiceNotRunning }
	a := newApp(`{"confirm":true}`, nil)
	if ok, _ := a.confirmUninstall(false, nil); ok || calls != 1 || a.machineFail == nil || a.machineFail.code != "confirm_unavailable" {
		t.Fatalf("ordinary uninstall: proceeded %t, asked %d times, error %v", ok, calls, a.machineFail)
	}
	calls = 0
	a = newApp(`{"confirm":true}`, nil)
	ok, _ := a.confirmUninstall(false, func() error {
		t.Setenv(devconfig.EnvHome, "relative-home")
		return nil
	})
	if ok || calls != 1 || a.machineFail == nil || !strings.Contains(a.machineFail.message, "cannot be resolved") {
		t.Fatalf("invalid home after repair: proceeded %t, asked %d times, error %v", ok, calls, a.machineFail)
	}
}

func TestDesktopUninstallRepairRejectsUserPlans(t *testing.T) {
	source := filepath.Join(t.TempDir(), "openbox.exe")
	ops, err := uninstallApprovalRepairOps(source, os.ErrNotExist)
	if err != nil {
		t.Fatal(err)
	}
	_, err = activation.WriteAdminPlan(t.TempDir(), activation.AdminPlan{Purpose: uninstallApprovalRepair, Ops: ops})
	if err == nil || !strings.Contains(err.Error(), "unknown admin plan purpose") {
		t.Fatalf("persisted repair plan: %v", err)
	}
	a, _, _ := testApp(nil)
	if code := a.runAdminApply([]string{"--" + uninstallApprovalRepair, "--plan", source}); code != exitUsage {
		t.Fatalf("accepted a plan argument alongside the fixed uninstall repair (exit %d)", code)
	}
}

func desktopProcessFixture(t *testing.T, running, known bool) {
	t.Helper()
	prev := desktopAppRunningFn
	desktopAppRunningFn = func(context.Context) (bool, bool) { return running, known }
	t.Cleanup(func() { desktopAppRunningFn = prev })
}

func TestDesktopUninstallMacPurgesInAppAndKeepsTheRuntime(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS in-app uninstall")
	}
	w := newWipeMachine(t)
	desktopProcessFixture(t, true, true)
	cli := filepath.Join(w.home, ".local", "bin", "openbox")
	helper := filepath.Join(w.home, ".local", "bin", "openbox-confirm")
	prefs := filepath.Join(w.home, "Library", "Preferences", desktopIdentifier+".plist")
	for _, path := range []string{cli, helper, prefs} {
		writeFile(t, path, "keep")
	}
	run := func(mode string) int {
		a, _ := w.app(t)
		a.newPrompt = a.machinePrompt
		a.stdin = strings.NewReader(`{"confirm":true}`)
		return a.transferEntry([]string{"uninstall", mode, "--json"})
	}
	if run("--desktop") == exitOK || !exists(w.store) {
		t.Fatal("macOS accepted standalone removal or lost data after refusing it")
	}
	if code := run("--purge-home"); code != exitOK {
		t.Fatalf("in-app purge returned %d", code)
	}
	gone(t, "OpenBox home", w.openboxHome)
	for _, path := range append([]string{cli, helper, prefs}, w.appData...) {
		if !exists(path) {
			t.Fatalf("in-app purge removed %s", path)
		}
	}
}

func TestDesktopUninstallRequiresClosedAppAndConfirmsActualRemoval(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the standalone desktop uninstaller is a Windows entry point")
	}
	w := newWipeMachine(t)
	desktopProcessFixture(t, true, true)
	run := func(answer string) (*app, int) {
		t.Helper()
		a, _ := w.app(t)
		a.newPrompt = a.machinePrompt
		a.stdin = strings.NewReader(answer)
		code := a.transferEntry([]string{"uninstall", "--desktop", "--json"})
		return a, code
	}
	for _, known := range []bool{true, false} {
		desktopAppRunningFn = func(context.Context) (bool, bool) { return known, known }
		a, code := run(`{"confirm":true}`)
		if code == exitOK || a.resultFields["desktop_removed"] == true || !exists(w.store) {
			t.Fatalf("running/unknown process permitted removal: %v, %d", a.resultFields, code)
		}
	}
	desktopAppRunningFn = func(context.Context) (bool, bool) { return false, true }
	a, _ := run(`{"confirm":false}`)
	if a.resultFields["desktop_removed"] == true || !exists(w.store) {
		t.Fatal("cancelled removal lost data")
	}
	writeFile(t, filepath.Join(w.home, ".openbox", "codex", "hook-trust.json"), "{}")
	unrelated := filepath.Join(w.home, ".local", "bin", "my-tool")
	writeFile(t, unrelated, "keep")
	for i := 0; i < 2; i++ {
		a, code := run(`{"confirm":true}`)
		if code != exitOK || a.resultFields["desktop_removed"] != true {
			t.Fatalf("removal pass %d: %d, %s, %v", i, code, a.lastError, a.machineFail)
		}
		gone(t, "home", w.openboxHome)
		for _, dir := range w.appData {
			gone(t, "desktop data", dir)
		}
		if !exists(unrelated) || !exists(w.managedFile) {
			t.Fatal("removed an unrelated file")
		}
	}
}

func TestUninstallWindowsClosesLocksBeforeRemovingOnlyEmptyDirectories(t *testing.T) {
	home := t.TempDir()
	lease := filepath.Join(home, "finops", "worker-test.lock")
	lock := filepath.Join(home, ".transfer.lock")
	data := filepath.Join(home, "finops", "journal")
	for _, p := range []string{lease, lock, data} {
		writeFile(t, p, "test")
	}
	var released []string
	st := &uninstallState{finopsLeasePath: lease, finopsRelease: func() {
		if exists(data) || !exists(lease) || !exists(lock) {
			t.Fatal("released before data was removed under its locks")
		}
		released = append(released, "finops")
	}}
	concurrent := filepath.Join(home, "new-file")
	a := app{uninstallLocks: []uninstallLock{{lock, func() {
		released = append(released, "transfer")
		writeFile(t, concurrent, "new install")
	}}}}
	if err := a.removeLockedWindowsHome(st, home); err == nil || !exists(concurrent) {
		t.Fatal("reported completion or deleted data written after unlocking")
	}
	if strings.Join(released, ",") != "finops,transfer" {
		t.Fatal(released)
	}
	gone(t, "transfer lock", lock)
	gone(t, "worker lease", lease)
}

func TestDesktopUninstallWindowsDriverCanRetryAfterTaskFailure(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the standalone desktop uninstaller is a Windows entry point")
	}
	root := isolateTaskUninstall(t)
	t.Chdir(t.TempDir())
	desktopProcessFixture(t, false, true)
	original := listUninstallTasks
	t.Cleanup(func() { listUninstallTasks = original })
	registered, refuseStop := true, true
	listUninstallTasks = func(string) ([]uninstallTask, error) {
		if !registered {
			return nil, nil
		}
		return []uninstallTask{{"telemetry", "ai.openbox.telemetry", func() error {
			if refuseStop {
				return errors.New("access denied in test")
			}
			registered = false
			return nil
		}}}, nil
	}
	writeFile(t, filepath.Join(root, "history", "session"), "test")
	run := func(answer string) (int, string) {
		a, out, _ := testApp(nil)
		a.getenv, a.newPrompt, a.stdin = os.Getenv, a.machinePrompt, strings.NewReader(answer)
		return a.desktopUninstallReport(), out.String()
	}
	if code, _ := run(`{"confirm":false}`); code == exitOK || !exists(root) || !registered {
		t.Fatal("cancelled confirmation removed OpenBox")
	}
	if code, message := run(`{"confirm":true}`); code == exitOK || !strings.Contains(message, "access denied in test") || !exists(root) {
		t.Fatalf("missing retryable task error: %d %q", code, message)
	}
	// A partial uninstall may already have removed the approval service.
	// Retry must repair it, obtain a new Yes and only then finish the purge.
	oldRepair, oldConsent := requestUninstallApprovalRepair, serviceConsentFn
	t.Cleanup(func() { requestUninstallApprovalRepair, serviceConsentFn = oldRepair, oldConsent })
	repaired, allowRemoval := false, false
	requestUninstallApprovalRepair = func() error { repaired = true; return nil }
	serviceConsentFn = func(string) error {
		if !repaired {
			return errApprovalServiceNotRunning
		}
		if !allowRemoval {
			return errNotConfirmed
		}
		return nil
	}
	if code, _ := run(`{"confirm":true}`); code == exitOK || !repaired || !registered || !exists(root) {
		t.Fatal("retry after partial uninstall must obtain secure consent before cleanup")
	}
	allowRemoval = true
	refuseStop = false
	for range 2 {
		if code, message := run(`{"confirm":true}`); code != exitOK || registered || exists(root) {
			t.Fatalf("verified removal: %d %q", code, message)
		}
	}
}

func TestDesktopUninstallRecoversSetupOnlyAfterItsOwnerExits(t *testing.T) {
	root := isolateTaskUninstall(t)
	id, err := setuptransaction.Begin(root, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := setuptransaction.Path(root, id)
	if err != nil {
		t.Fatal(err)
	}
	a, _, _ := testApp(nil)
	if err := a.restoreUninstallSetup(root); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("took over a live setup: %v", err)
	}
	if err := setuptransaction.Update(dir, func(state *setuptransaction.State) error {
		state.OwnerIdentity = "previous-process"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.restoreUninstallSetup(root); err != nil {
		t.Fatal(err)
	}
	state, err := setuptransaction.Read(dir)
	if err != nil || state.Status != "rolled_back" {
		t.Fatalf("setup was not restored: %v, %v", state.Status, err)
	}
}

func TestDesktopRuntimeChecksFileIdentityAgainBeforeRemoval(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "openbox")
	writeFile(t, target, "first")
	original, err := desktopRuntimeFileInfo(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(target, filepath.Join(dir, "first")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, target, "other")
	if err := os.Chtimes(target, original.ModTime(), original.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := removeDesktopRuntime([]installedDesktopFile{{target, original}}); err == nil {
		t.Fatal("removed replacement")
	}
	if content, err := os.ReadFile(target); err != nil || string(content) != "other" {
		t.Fatalf("replacement: %q %v", content, err)
	}
	if err := os.Rename(filepath.Join(dir, "first"), target); err != nil {
		t.Fatal(err)
	}
	writeFile(t, target, "updated in place")
	if err := removeDesktopRuntime([]installedDesktopFile{{target, original}}); err == nil {
		t.Fatal("removed modified file")
	}
	updated, err := desktopRuntimeFileInfo(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := removeDesktopRuntime([]installedDesktopFile{{target, updated}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unchanged file was not removed: %v", err)
	}
	if err := removeDesktopRuntime([]installedDesktopFile{{target, original}}); err != nil {
		t.Fatal(err)
	}
}

func TestDesktopRemovalVersionRefusesNewerOrUnknownProtection(t *testing.T) {
	const prefix = `{"schema_version":1,"version":"1.0.0"`
	for _, protection := range []string{"", `,"session_protection_version":0`, `,"session_protection_version":1`} {
		if err := checkRemovalVersion([]byte(prefix+protection+"}"), "1.1.0"); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range []string{"null", "2", "-1", `"1"`} {
		if err := checkRemovalVersion([]byte(prefix+`,"session_protection_version":`+value+"}"), "1.1.0"); err == nil {
			t.Fatalf("accepted protection %s", value)
		}
	}
	if err := checkRemovalVersion([]byte(prefix+"}"), "0.9.0"); err == nil {
		t.Fatal("accepted newer installed version")
	}
}
