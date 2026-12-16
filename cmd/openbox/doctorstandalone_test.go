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
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/blocklist"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// doctorGoldenUpdate rewrites the doctor goldens from current output when set.
const doctorGoldenUpdate = "OPENBOX_UPDATE_DOCTOR_GOLDEN"

var doctorFixedNow = time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)

const doctorRepoRule = "version: 1\nrules:\n" +
	"  - label: no-secrets-dir\n" +
	"    instruction: keep out of secrets/**\n" +
	"    check:\n      kind: path_scope\n      deny: [\"secrets/**\"]\n" +
	"    on_violation: block\n    on_timeout: block\n    reason_policy: optional\n    owner: me\n"

type doctorStandaloneFixture struct {
	home, checkout, agentID string
}

// doctorStandaloneSetup is a standalone claude-code install in an isolated
// home, with every seam the standalone section reads pinned.
func doctorStandaloneSetup(t *testing.T) doctorStandaloneFixture {
	t.Helper()
	home := isolateHomeUnbound(t)
	clearAgentEnv(t)
	for _, k := range []string{devconfig.EnvMode, "OPENBOX_SAFETY_ENABLED", "OPENBOX_SAFETY_PRESET"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "absent.json"))
	id, err := identity.Ensure(home)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath, err := devconfig.DevConfigWritePathFor("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteConfig(cfgPath, devconfig.Update{Mode: devconfig.ModeStandalone, AgentID: id.AgentID}); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.EnsureDefault(store.Dir(home)); err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()

	savedGOOS, savedNow, savedRelease, savedScanner, savedCheckout := lmsGOOS, doctorNow, releaseAssets, doctorScannerStatus, doctorCheckout
	t.Cleanup(func() {
		lmsGOOS, doctorNow, releaseAssets, doctorScannerStatus, doctorCheckout = savedGOOS, savedNow, savedRelease, savedScanner, savedCheckout
	})
	lmsGOOS = "linux"
	doctorNow = func() time.Time { return doctorFixedNow }
	releaseAssets = func() (blocklist.List, error) {
		return blocklist.List{CorpusVersion: "v4.2.4", Rules: []string{"ATR-2026-00121"}, SignedAt: time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)}, nil
	}
	doctorScannerStatus = func(context.Context, string) (scanner.Status, error) {
		return scanner.Status{CorpusVersion: "v4.2.4", Rules: 312}, nil
	}
	doctorCheckout = func() string { return checkout }
	return doctorStandaloneFixture{home: home, checkout: checkout, agentID: id.AgentID}
}

func doctorWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f doctorStandaloneFixture) render(t *testing.T) string {
	t.Helper()
	a, out, _ := testApp(nil)
	a.reportStandalone()
	s := out.String()
	s = strings.ReplaceAll(s, f.checkout, "$CHECKOUT")
	s = strings.ReplaceAll(s, f.home, "$HOME")
	return strings.ReplaceAll(s, f.agentID, "$AGENT")
}

func doctorCompareGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join(doctorTestdata, name)
	if os.Getenv(doctorGoldenUpdate) != "" {
		doctorWrite(t, path, got)
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (set %s=1 to write it): %v", doctorGoldenUpdate, err)
	}
	if got != string(want) {
		t.Fatalf("standalone section differs from %s:\n--- got\n%s\n--- want\n%s", path, got, want)
	}
}

// doctorTestdata is absolute: isolateHomeUnbound changes directory.
var doctorTestdata = func() string {
	p, err := filepath.Abs(filepath.Join("testdata", "doctor"))
	if err != nil {
		panic(err)
	}
	return p
}()

func TestDoctorStandaloneHealthyGolden(t *testing.T) {
	f := doctorStandaloneSetup(t)
	doctorWrite(t, filepath.Join(f.checkout, ".openbox", "constraints.yaml"), doctorRepoRule)
	doctorCompareGolden(t, "standalone-healthy.golden", f.render(t))
}

func TestDoctorStandaloneBrokenGolden(t *testing.T) {
	f := doctorStandaloneSetup(t)
	releaseAssets = func() (blocklist.List, error) {
		return blocklist.List{}, errors.New(blocklist.CatalogueFileName + ": signature does not verify")
	}
	doctorScannerStatus = func(context.Context, string) (scanner.Status, error) {
		return scanner.Status{}, scanner.ErrUnreachable
	}
	if err := os.Remove(identity.Path(f.home)); err != nil {
		t.Fatal(err)
	}
	doctorWrite(t, filepath.Join(f.home, "rules.yaml"), "version: 9\nrules: []\n")
	doctorCompareGolden(t, "standalone-broken.golden", f.render(t))
}

func TestDoctorStandaloneSectionIsAbsentInCloud(t *testing.T) {
	isolateHomeUnbound(t)
	t.Setenv(devconfig.EnvMode, "")
	os.Unsetenv(devconfig.EnvMode)
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "absent.json"))
	a, out, _ := testApp(nil)
	a.reportStandalone()
	if out.Len() != 0 {
		t.Fatalf("a cloud machine printed a standalone section:\n%s", out)
	}
}

// The whole doctor run in standalone: the server rows are gone, the identity
// rows say standalone rather than "governing nothing", and the standalone
// section is there.
func TestDoctorStandaloneSkipsTheServerRows(t *testing.T) {
	f := doctorStandaloneSetup(t)
	nothingIsListening(t)
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb, getenv: os.Getenv}
	if code := a.runDoctor(nil); code != exitOK {
		t.Fatalf("doctor exit = %d; stderr=%q", code, errb.String())
	}
	s := out.String()
	for _, banned := range []string{"\nControl plane\n", "  login ", "Org constraints", "governing nothing", "\nLocal gateway", "\nLanes (", "\nSpooled evidence"} {
		if strings.Contains(s, banned) {
			t.Errorf("standalone doctor printed %q:\n%s", banned, s)
		}
	}
	for _, want := range []string{"\nStandalone", "standalone; local agent " + f.agentID} {
		if !strings.Contains(s, want) {
			t.Errorf("standalone doctor does not print %q:\n%s", want, s)
		}
	}
}

// A version-2 repo file with a rule OpenBox has not written an id for, and
// no lockfile: doctor names both so the developer knows the rule is not
// checked yet and how to fix it.
func TestDoctorStandaloneReportsMissingIDAndUncompiled(t *testing.T) {
	f := doctorStandaloneSetup(t)
	doctorWrite(t, filepath.Join(f.checkout, ".openbox", "constraints.yaml"),
		"version: 2\nrules:\n  - text: Do not change example-backend\n")
	out := f.render(t)
	for _, want := range []string{
		"rules.missing_id: 1 rule(s) have no id yet (do-not-change-example-backend)",
		"rules.uncompiled: 1 rule(s) are not checked yet (do-not-change-example-backend)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor does not say %q:\n%s", want, out)
		}
	}
}
