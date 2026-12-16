package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func releaseBuildForTest(t *testing.T) {
	t.Helper()
	prev := devconfig.BuildChannel
	devconfig.BuildChannel = devconfig.ReleaseChannel
	t.Cleanup(func() { devconfig.BuildChannel = prev })
}

// cloudDoctorSetup is a cloud install with the safety section's seams pinned.
func cloudDoctorSetup(t *testing.T) string {
	t.Helper()
	home := doctorStandaloneSetup(t).home
	cfgPath, err := devconfig.DevConfigWritePathFor("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"mode":"cloud","agent_id":"a-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestDoctorCloudSafetySection(t *testing.T) {
	home := cloudDoctorSetup(t)
	unsetEnvs(t, devconfig.EnvOrgSigningPubKey, devconfig.EnvOrgSigningKeyID)
	a, out, _ := testApp(nil)
	a.reportCloudSafety()
	s := out.String()
	for _, want := range []string{"Safety check", "safety", "on, preset", "enforced", "scanner", "running",
		"signing pin", "MISSING", "bundle", "no verified bundle cached yet", "signature"} {
		if !strings.Contains(s, want) {
			t.Errorf("cloud safety section lacks %q:\n%s", want, s)
		}
	}

	// A pinned key, a cached bundle that does not verify (doctor checks it
	// against the pin and never calls it verified) and a stale index.
	cfgPath, _ := devconfig.DevConfigWritePathFor("claude-code")
	pin := `{"mode":"cloud","agent_id":"a-1","org_signing_pubkey":"` + pinKey(1) + `","org_signing_key_id":"k1"}`
	if err := os.WriteFile(cfgPath, []byte(pin), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvOrganization, "acme")
	bundle := filepath.Join(store.Dir(home), "bundle", strings.Repeat("ab", 32)+".json")
	doctorWrite(t, bundle, "{}")
	old := doctorFixedNow.Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(bundle, old, old); err != nil {
		t.Fatal(err)
	}
	a, out, _ = testApp(nil)
	a.reportCloudSafety()
	s = out.String()
	if strings.Contains(s, "verified 8d") || strings.Contains(s, "bundle       STALE") {
		t.Errorf("a bundle that does not verify was reported as verified:\n%s", s)
	}
	for _, want := range []string{"claude-code: key k1 (from user)", "claude-code: no verified bundle cached yet"} {
		if !strings.Contains(s, want) {
			t.Errorf("cloud safety section lacks %q:\n%s", want, s)
		}
	}
}

func TestDoctorCloudSafetyReportsAStoppedScanner(t *testing.T) {
	cloudDoctorSetup(t)
	doctorScannerStatus = func(context.Context, string) (scanner.Status, error) { return scanner.Status{}, scanner.ErrUnreachable }
	a, out, _ := testApp(nil)
	a.reportCloudSafety()
	if !strings.Contains(out.String(), "NOT RUNNING") {
		t.Fatalf("stdout = %s", out)
	}
}

func TestDoctorNamesLooseningSources(t *testing.T) {
	cloudDoctorSetup(t)
	t.Setenv(devconfig.EnvLocalConstraints, "0")
	a, out, _ := testApp(nil)
	a.reportLoosening()
	for _, want := range []string{"OPENBOX_LOCAL_CONSTRAINTS=0 is ignored", devconfig.EnvManagedConfig} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("loosening rows lack %q:\n%s", want, out)
		}
	}

	unsetEnvs(t, devconfig.EnvLocalConstraints, devconfig.EnvManagedConfig, devconfig.EnvHome, devconfig.EnvConfigPath)
	a, out, _ = testApp(nil)
	a.reportLoosening()
	if !strings.Contains(out.String(), "loosening    none") {
		t.Errorf("a clean machine reported loosening:\n%s", out)
	}
}

func TestDoctorFailsOnTheDevelopmentKeyInAReleaseBuild(t *testing.T) {
	doctorStandaloneSetup(t)
	nothingIsListening(t)
	releaseBuildForTest(t)
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, getenv: os.Getenv}
	if code := a.runDoctor(nil); code != exitError {
		t.Fatalf("doctor exit = %d, want %d on a release build with the development key", code, exitError)
	}
	if !strings.Contains(out.String(), "FAIL: this is a release build") ||
		!strings.Contains(out.String(), "DEVELOPMENT KEY IN A RELEASE BUILD") {
		t.Fatalf("stdout = %s", out.String())
	}
}

func TestDoctorReportsABrokenManagedFile(t *testing.T) {
	doctorStandaloneSetup(t)
	nothingIsListening(t)
	managed := filepath.Join(t.TempDir(), "managed.json")
	doctorWrite(t, managed, "{not json")
	t.Setenv(devconfig.EnvManagedConfig, managed)
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, getenv: os.Getenv}
	a.runDoctor(nil)
	for _, want := range []string{"PRESENT BUT UNREADABLE", "strictest values", "cannot be read or parsed"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("doctor lacks %q:\n%s", want, out.String())
		}
	}
}

func unsetEnvs(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		t.Setenv(n, "")
		os.Unsetenv(n)
	}
}

// A check raised by hand while its confirmed lowering is still in the file:
// doctor says the lowering was not withdrawn and names the command that does.
// Raised through the CLI, the line goes.
func TestDoctorNamesAConfirmedLoweringARaiseByHandLeftValid(t *testing.T) {
	home := safetySettingsHome(t)
	check := warnedCheck(t)
	fakeConfirm(t, nil)
	if code, _, errOut := safetySettingsRun(t, home, "set", check, "off"); code != exitOK {
		t.Fatalf("set off: exit %d, %s", code, errOut)
	}
	dir := store.Dir(home)
	flat := func() string {
		a, out, _ := testApp(nil)
		a.reportLoosening()
		return strings.Join(strings.Fields(out.String()), " ")
	}
	if got := flat(); strings.Contains(got, "stale seal") {
		t.Fatalf("a check at its sealed lowering was named:\n%s", got)
	}
	f, err := settings.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.Checks[check] = settings.Enforce
	if err := settings.Save(dir, f); err != nil {
		t.Fatal(err)
	}
	fix := "`openbox safety set " + check + " enforce`"
	if got := flat(); !strings.Contains(got, "stale seal") || !strings.Contains(got, "checks."+check+"=enforce was raised by hand") || !strings.Contains(got, fix) {
		t.Fatalf("doctor does not name the hand raise:\n%s", got)
	}
	if code, _, errOut := safetySettingsRun(t, home, "set", check, "enforce"); code != exitOK {
		t.Fatalf("set enforce: exit %d, %s", code, errOut)
	}
	if got := flat(); strings.Contains(got, "stale seal") {
		t.Fatalf("the line stayed after a raise through the CLI:\n%s", got)
	}
}

// downStore is a generation store that reads and cannot be written (or cannot
// be read), as a locked Keychain is.
type downStore struct{ readErr, advErr error }

func (d downStore) Read() (weakening.Doc, error) {
	if d.readErr != nil {
		return nil, d.readErr
	}
	return weakening.Doc{}, nil
}

func (d downStore) Advance(string, []string) (weakening.Doc, error) { return nil, d.advErr }

// A raise whose generation cannot be advanced is a visible failure: the CLI
// exits non-zero, says nothing was written, and the confirmed lowering stays as
// it was rather than being left valid under a file that claims a raise. With the
// store unreadable doctor names the store.
func TestARaiseWhenTheGenerationStoreIsDownFailsAndDoctorNamesTheStore(t *testing.T) {
	home := safetySettingsHome(t)
	check := warnedCheck(t)
	fakeConfirm(t, nil)
	if code, _, errOut := safetySettingsRun(t, home, "set", check, "off"); code != exitOK {
		t.Fatalf("set off: exit %d, %s", code, errOut)
	}
	dir := store.Dir(home)
	before, err := os.ReadFile(filepath.Join(dir, settings.FileName))
	if err != nil {
		t.Fatal(err)
	}

	restore := weakening.SetStore(downStore{advErr: errors.New("the Keychain would ask before this program may write")})
	code, _, errOut := safetySettingsRun(t, home, "set", check, "enforce")
	restore()
	if code == exitOK {
		t.Fatal("a raise was reported as made with the generation store unwritable")
	}
	if !strings.Contains(errOut, "nothing was written") {
		t.Fatalf("the refusal does not say nothing was written:\n%s", errOut)
	}
	after, err := os.ReadFile(filepath.Join(dir, settings.FileName))
	if err != nil || string(after) != string(before) {
		t.Fatalf("the refused raise changed settings.json (%v):\n%s\n->\n%s", err, before, after)
	}

	defer weakening.SetStore(downStore{readErr: errors.New("the Keychain is locked")})()
	a, out, _ := testApp(nil)
	a.reportLoosening()
	got := strings.Join(strings.Fields(out.String()), " ")
	if !strings.Contains(got, "seal generations") || !strings.Contains(got, "UNUSABLE") || !strings.Contains(got, "the Keychain is locked") {
		t.Fatalf("doctor does not name the unusable store:\n%s", got)
	}
}
