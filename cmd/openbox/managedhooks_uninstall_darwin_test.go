package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestMacDesktopRetryUninstallAfterLegacyUpdate(t *testing.T) {
	testMacDesktopUninstall(t, false, false)
}

func TestMacDesktopPausedUninstall(t *testing.T) {
	testMacDesktopUninstall(t, true, false)
}

func TestMacDesktopUninstallAfterInterruptedResume(t *testing.T) {
	testMacDesktopUninstall(t, true, true)
}

func testMacDesktopUninstall(t *testing.T, paused, interruptedResume bool) {
	t.Helper()
	w := newWipeMachine(t)
	isolateManaged(t)
	onMac(t, "27.0", t.TempDir())
	engine := writeAdminEngineForTest(t)
	bin := filepath.Dir(engine)
	legacy := filepath.Join(bin, ".desktop-update.lock")
	if err := os.WriteFile(legacy, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	companion := filepath.Join(bin, approvalAppBundle, "Contents", "Info.plist")
	writeManagedForTest(t, companion, []byte("<plist/>"))
	writeManagedForTest(t, filepath.Join(bin, lms.JevBundleDir, "openbox-jev"), []byte("scorer fixture"))
	// Recovery can be interrupted before the rollback manifest is written.
	recovery := filepath.Join(desktopApprovalRecoveryDir(), lms.JevBundleDir, "partial-model")
	writeManagedForTest(t, recovery, []byte("partial rollback copy"))
	allow := filepath.Join(t.TempDir(), "allow")
	writeHelper(t, filepath.Join(bin, confirm.Binary), fmt.Sprintf("test -f %q", allow))
	oldConfirm, oldElevate, oldLoad := confirmOutOfBand, elevateFn, loadRootAdminPlan
	t.Cleanup(func() { confirmOutOfBand, elevateFn, loadRootAdminPlan = oldConfirm, oldElevate, oldLoad })
	confirmOutOfBand = systemConfirm
	var prompts int
	verifyHelper = func(context.Context, string) error {
		prompts++
		return nil
	}
	var plan string
	var planned activation.AdminPlanRef
	elevateFn = func(_ *app, path activation.AdminPlanRef) (elevation, string) {
		plan, planned = path.Path, path
		return elevationNeedsApp, ""
	}
	loadRootAdminPlan = func(path string) (activation.AdminPlan, error) {
		return activation.LoadOwnAdminPlan(path, w.home)
	}
	for _, tool := range []string{"claude-code", "codex"} {
		raw, err := providers.MergeManagedHooks(tool, nil, engine, "")
		if err != nil {
			t.Fatal(err)
		}
		writeManagedForTest(t, devconfig.ManagedHooksFileHere(tool).Path, raw)
	}
	if devconfig.ManagedHooksFileHere("muse").HasLane() {
		t.Fatal("Muse should have only its user-level hook registration on macOS")
	}
	museSettings := installMuseTelemetry(t, w.installedMachine, "")

	var pause *protectionRecord
	var suspended string
	if paused {
		unit := identityOf(scannerUnitSpec(), w.home)
		suspended = unit.unitPath + ".paused"
		writeFile(t, suspended, "paused scanner")
		digest, err := protectionUnitDigest(suspended)
		if err != nil {
			t.Fatal(err)
		}
		pause, err = beginProtection(w.openboxHome)
		if err != nil {
			t.Fatal(err)
		}
		pause.Phase, pause.InventorySaved, pause.FilesDetached = "paused", true, true
		pause.Services = []protectionService{{Name: unit.serviceLabel, Digest: digest, Loaded: true}}
		if err := pause.save(w.openboxHome); err != nil {
			t.Fatal(err)
		}
		supervisor := run
		run = func(name string, args ...string) error {
			if name == "launchctl" && args[0] == "print" {
				return errors.New("Could not find service")
			}
			if name == "launchctl" && args[0] == "bootstrap" {
				t.Fatal("uninstall tried to restart a service")
			}
			return supervisor(name, args...)
		}
	}

	uninstall := func() (*app, int, string) {
		a, out := w.app(t)
		a.newPrompt = a.machinePrompt
		a.stdin = strings.NewReader(`{"confirm":true}`)
		code := a.transferEntry([]string{"uninstall", "--purge-home", "--json"})
		return a, code, out.String()
	}
	a, code, out := uninstall()
	if code == exitOK || a.machineFail == nil || a.machineFail.code != "not_confirmed" || prompts != 1 ||
		plan != "" || !exists(legacy) || !exists(recovery) || !exists(w.store) || !exists(museSettings) {
		t.Fatalf("declining native confirmation did not leave the installation intact (exit %d): %s", code, out)
	}
	if paused {
		if s, err := readProtection(w.openboxHome); err != nil || s == nil || s.Phase != "paused" || !exists(suspended) {
			t.Fatalf("declining uninstall disturbed the pause: %v", err)
		}
	}

	writeFile(t, allow, "")
	a, code, out = uninstall()
	if code != exitOK || a.resultFields["pending_admin"] != true || plan == "" || prompts != 2 ||
		!exists(bin) || !exists(w.store) {
		t.Fatalf("expected pending administrator approval (exit %d): %s", code, out)
	}
	if paused {
		state, err := readProtection(w.openboxHome)
		if err != nil || state == nil || state.Phase != "uninstalling" || state.AdminPlan != plan {
			t.Fatalf("removal lost its administrator step: %v", err)
		}
		status, lines := w.app(t)
		if code := status.transferEntry([]string{protectionCommand, "status", "--json"}); code != exitOK ||
			status.resultFields["phase"] != "uninstalling" || status.resultFields["eligible"] != false {
			t.Fatalf("removal was reported as a pause: %s", lines)
		}
		resume, lines := w.app(t)
		if code := resume.transferEntry([]string{protectionCommand, "resume", "--json"}); code != exitError ||
			!strings.Contains(lines.String(), "Finish removing") {
			t.Fatalf("Resume competed with the removal: %s", lines)
		}
		// Even the right plan needs a successful live readback.
		early, lines := w.app(t)
		early.geteuid = func() int { return 501 }
		if code := early.transferEntry([]string{"admin-finalize", "--plan", plan, "--json"}); code != exitError ||
			early.machineFail == nil || early.machineFail.code != "not_confirmed" || !exists(plan) {
			t.Fatalf("unapplied plan did not survive failed readback: %s", lines)
		}
	}
	admin, adminOut := w.app(t)
	admin.geteuid = func() int { return 0 }
	if code := admin.transferEntry(append(adminApplyArgs(planned), "--json")); code != exitOK {
		t.Fatalf("admin-apply exit %d: %s", code, adminOut)
	}
	if paused {
		gone(t, "suspended service", suspended)
	}
	if interruptedResume {
		// The old app applied the removal but refused to finalize it. Following
		// its Resume instruction then stopped at the missing service definition.
		pause.Phase = "resuming"
		if err := pause.save(w.openboxHome); err != nil {
			t.Fatal(err)
		}
	} else {
		finalize, finalizeOut := w.app(t)
		finalize.geteuid = func() int { return 501 }
		if code := finalize.transferEntry([]string{"admin-finalize", "--plan", plan, "--json"}); code != exitOK || finalize.resultFields["confirmed"] != true {
			t.Fatalf("admin-finalize exit %d: %s", code, finalizeOut)
		}
	}

	a, code, out = uninstall()
	if code != exitOK || a.resultFields["pending_admin"] == true || prompts != 2 {
		t.Fatalf("Retry Uninstall could not finish after the administrator step (exit %d): %s", code, out)
	}
	gone(t, "administrator-owned engine folder", bin)
	gone(t, "OpenBox home", w.openboxHome)
	gone(t, "Muse's user-level installation", museSettings)
	for _, tool := range []string{"claude-code", "codex"} {
		if providers.ManagedHooksMentioned(tool, managedDoc(t, tool)) {
			t.Errorf("%s managed hooks survived uninstall", tool)
		}
	}
}

func TestMacDesktopUninstallRejectsUnrelatedPlans(t *testing.T) {
	h, home, _ := pauseLifecycleHarness(t)
	isolateManaged(t)
	s, err := beginProtection(home)
	if err != nil {
		t.Fatal(err)
	}
	writePlan := func(purpose, op string) string {
		t.Helper()
		plan, err := activation.WriteAdminPlan(h.home, activation.AdminPlan{
			Purpose: purpose, Ops: []activation.AdminOp{{Kind: op}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return plan.Path
	}
	owned := writePlan(activation.AdminPurposeRemoveHooks, activation.AdminOpRemoveManagedClaude)
	other := writePlan(activation.AdminPurposeRemoveHooks, activation.AdminOpRemoveManagedCodex)
	install := writePlan(activation.AdminPurposeInstallHooks, activation.AdminOpWriteManagedClaude)
	for _, test := range []struct {
		plan  string
		flags []string
	}{
		{owned, []string{"--plan", other}},
		{owned, []string{"--plan", owned, "--plan", other}},
		{install, []string{"--plan", install}},
	} {
		s.Phase, s.AdminPlan = "uninstalling", test.plan
		if err := s.save(home); err != nil {
			t.Fatal(err)
		}
		a, out, _ := testApp(map[string]string{"HOME": h.home})
		a.geteuid = func() int { return 501 }
		if code := a.transferEntry(append([]string{"admin-finalize", "--json"}, test.flags...)); code != exitError ||
			a.machineFail == nil || a.machineFail.code != "bad_plan" || !exists(other) || !exists(install) {
			t.Fatalf("unexpected finalization of %v: %s", test.flags, out)
		}
	}
}

func TestMacDesktopUninstallKeepsUnfinishedProtection(t *testing.T) {
	h, home, _ := pauseLifecycleHarness(t)
	isolateManaged(t)
	prompts := fakeConfirm(t, nil)
	s, err := beginProtection(home)
	if err != nil {
		t.Fatal(err)
	}
	unit := identityOf(scannerUnitSpec(), h.home)
	s.InventorySaved, s.FilesDetached = true, true
	s.Services = []protectionService{{Name: unit.serviceLabel, Loaded: true}}
	blocked := func() {
		t.Helper()
		if err := s.save(home); err != nil {
			t.Fatal(err)
		}
		a, out, _ := testApp(map[string]string{"HOME": h.home})
		a.newPrompt = a.machinePrompt
		a.stdin = strings.NewReader(`{"confirm":true}`)
		if code := a.transferEntry([]string{"uninstall", "--json", "--purge-home"}); code != exitError {
			t.Fatalf("uninstall admitted during %s: %s", s.Phase, out)
		}
		result := terminalEvent(t, requireMachineLines(t, out.String()))
		if result["code"] != "uninstall_protection_pending" || strings.Contains(out.String(), "Settings") || len(*prompts) != 0 {
			t.Fatalf("unexpected preflight response: %s", out)
		}
		if after, err := readProtection(home); err != nil || after == nil || after.Phase != s.Phase {
			t.Fatalf("interrupted %s changed: %v", s.Phase, err)
		}
	}
	blocked() // pausing
	s.Phase = "resuming"
	blocked() // no removal plan
	plan, err := activation.WriteAdminPlan(h.home, activation.AdminPlan{
		Purpose: activation.AdminPurposeRemoveHooks,
		Ops:     []activation.AdminOp{{Kind: activation.AdminOpRemoveManagedClaude}},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.AdminPlan = plan.Path
	blocked() // lifecycle has its own administrator step
	s.Phase = "paused"
	blocked() // an incomplete pause rollback is also reported as paused
	s.Phase = "resuming"
	s.AdminPlan = ""
	writeFile(t, unit.unitPath+".paused", "retained definition")
	blocked()
	if err := os.Rename(unit.unitPath+".paused", unit.unitPath); err != nil {
		t.Fatal(err)
	}
	blocked() // service restoration has already started
}
