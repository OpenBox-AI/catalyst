package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// Muse's hooks stay in its own settings and run the administrator-owned
// engine, with the enrollment on the administrator's record.
func TestMuseHooksRunTheAdministratorsEngine(t *testing.T) {
	isolateHome(t)
	t.Setenv("OPENBOX_HOME", filepath.Join(os.Getenv("HOME"), ".openbox"))
	home := os.Getenv("OPENBOX_HOME")
	seedCredentials(t, "muse")
	withMuseRunner(t, museVersion("1.4.0"))
	settings := museSettingsFile(t)
	admin := `\"` + devconfig.AdminEnginePath() + `\" hook muse`
	hooks := func() (at, total int) {
		raw, err := os.ReadFile(settings)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(raw), admin), strings.Count(string(raw), "hook muse ")
	}

	// An older version left the hooks on the developer's own copy.
	a, _, errb := testApp(nil)
	if code := a.run([]string{"init", "--provider", "muse"}); code != exitOK {
		t.Fatalf("init: %s", errb)
	}
	raw, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	older := strings.ReplaceAll(string(raw), devconfig.AdminEnginePath(), filepath.Join(home, "bin", "openbox"))
	if err := os.WriteFile(settings, []byte(older), 0o600); err != nil {
		t.Fatal(err)
	}
	if at, _ := hooks(); at != 0 {
		t.Fatal("the older install is not one")
	}
	if state, _, _ := toolHookState("muse"); state != hookStateNeedsMigration {
		t.Errorf("an older install is %s", state)
	}

	a, _, errb = testApp(nil)
	if code := a.run([]string{"init", "--provider", "muse"}); code != exitOK {
		t.Fatalf("second init: %s", errb)
	}
	if at, total := hooks(); at != total || total == 0 {
		t.Errorf("%d of %d hooks run the administrator's engine", at, total)
	}
	if state, _, detail := toolHookState("muse"); state != hookStateUserLevel {
		t.Errorf("state = %s (%s)", state, detail)
	}
	if used, err := managedEngineInUse(); err != nil || !used {
		t.Errorf("an app update would not update the engine Muse runs: %v, %v", used, err)
	}
	if !devconfig.EnrollmentRecordCurrent("muse") {
		t.Error("the administrator's record does not hold the enrollment")
	}
	// The scanner keeps the hooks on that engine.
	if err := os.WriteFile(settings, []byte(older), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sweepHookGuard(store.Dir(home), todayNow); err != nil {
		t.Fatal(err)
	}
	if at, total := hooks(); at != total {
		t.Errorf("after the sweep %d of %d hooks run the administrator's engine", at, total)
	}
	if !providers.UserHooksAtAdminEngine("muse") {
		t.Error("the restored hooks are not complete")
	}

	if !a.removeManagedHooks() {
		t.Fatal("the administrator step of an uninstall failed")
	}
	if _, recorded, _ := devconfig.RecordedEnrollment("muse"); recorded {
		t.Error("uninstall left the enrollment record")
	}
}
