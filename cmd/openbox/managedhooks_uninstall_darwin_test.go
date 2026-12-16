package main

import (
	"context"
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
	elevateFn = func(_ *app, path string) (elevation, string) {
		plan = path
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

	writeFile(t, allow, "")
	a, code, out = uninstall()
	if code != exitOK || a.resultFields["pending_admin"] != true || plan == "" || prompts != 2 ||
		!exists(bin) || !exists(w.store) {
		t.Fatalf("expected pending administrator approval (exit %d): %s", code, out)
	}
	admin, adminOut := w.app(t)
	admin.geteuid = func() int { return 0 }
	if code := admin.run([]string{"admin-apply", "--plan", plan, "--json"}); code != exitOK {
		t.Fatalf("admin-apply exit %d: %s", code, adminOut)
	}
	finalize, finalizeOut := w.app(t)
	finalize.geteuid = func() int { return 501 }
	if code := finalize.run([]string{"admin-finalize", "--plan", plan, "--json"}); code != exitOK || finalize.resultFields["confirmed"] != true {
		t.Fatalf("admin-finalize exit %d: %s", code, finalizeOut)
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
