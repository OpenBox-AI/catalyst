package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// A program that moves ~/.openbox away does not end the organization's
// checks: the compiled engine finds the administrator's record and denies.
func TestMovedHomeDoesNotEndTheOrganizationsChecks(t *testing.T) {
	m := newManagedMachine(t)
	org := fakecore.NewReal(t, fakecore.Script{Default: allowVerdict})
	account, err := devconfig.AccountID()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range provider.Supported() {
		m.enroll(t, m.home(), tool, org.URL())
		raw, err := devconfig.EnrollmentRecord{BaseURL: org.URL()}.Encode()
		if err != nil {
			t.Fatal(err)
		}
		writeManagedForTest(t, devconfig.EnrollmentRecordPath(account, tool), raw)
	}
	if err := os.Rename(m.home(), filepath.Join(m.account, ".old")); err != nil {
		t.Fatal(err)
	}
	for _, tool := range provider.Supported() {
		if out := m.call(t, tool, "moved-"+tool, "push", "git push origin main", nil); !denied(out) || !strings.Contains(out, "organization") {
			t.Errorf("%s: a push after ~/.openbox moved away was let through: %q", tool, out)
		}
	}
}

// The administrator step records an enrollment, keeps it current without a
// second prompt, and removes it when the tool goes Personal or is uninstalled.
func TestInstallRecordsTheEnrollment(t *testing.T) {
	const tool = "claude-code"
	home := filepath.Join(isolateStandaloneHome(t), ".openbox")
	t.Setenv(devconfig.EnvHome, home)
	t.Cleanup(devconfig.SetAccountHomeForTest(filepath.Dir(home)))
	prompts := countElevations(t)
	dev := filepath.Join(home, tool, "dev.json")
	if err := devconfig.WriteConfig(dev, devconfig.Update{AgentID: "a-1", BaseURL: "https://core.example.com"}); err != nil {
		t.Fatal(err)
	}
	install := func() {
		t.Helper()
		a, _, errb := standaloneTestApp(t)
		if !a.installManagedHooks(tool) {
			t.Fatalf("install: %s", errb)
		}
	}
	install()
	rec, recorded, err := devconfig.RecordedEnrollment(tool)
	if err != nil || !recorded || rec.BaseURL != "https://core.example.com" || rec.AgentID != "a-1" || *prompts != 1 {
		t.Fatalf("record = %+v, %v, %v after %d prompts", rec, recorded, err, *prompts)
	}
	install()
	if *prompts != 1 {
		t.Errorf("an unchanged enrollment prompted again: %d", *prompts)
	}
	initStandalone(t, tool)
	if _, recorded, err := devconfig.RecordedEnrollment(tool); err != nil || recorded || *prompts != 2 {
		t.Fatalf("after Personal setup: recorded %v, %v, %d prompts", recorded, err, *prompts)
	}
	if err := devconfig.WriteConfig(dev, devconfig.Update{Mode: devconfig.ModeCloud}); err != nil {
		t.Fatal(err)
	}
	install()
	a, _, errb := standaloneTestApp(t)
	if !a.removeManagedHooks() {
		t.Fatalf("remove: %s", errb)
	}
	if _, recorded, err := devconfig.RecordedEnrollment(tool); err != nil || recorded {
		t.Fatalf("after uninstall: recorded %v, %v", recorded, err)
	}
}
