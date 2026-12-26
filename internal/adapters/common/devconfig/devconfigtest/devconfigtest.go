// Package devconfigtest holds fixtures for tests that need a store shape the
// product no longer writes. It is test-only: TestDevconfigtestStaysTestOnly
// fails if a non-test file anywhere in the repo imports it.
package devconfigtest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// SetLegacyDID plants a developer_did on the dev config at path, simulating a
// pre-IAMv3 store. Nothing in the product writes one any more (a v3 identity
// never has one, and WriteWorkloadIdentity clears it), so exercising legacy
// detection needs a writer of its own.
func SetLegacyDID(path, did string) error {
	cfg, err := devconfig.Load(path)
	if err != nil {
		return err
	}
	cfg.DID = did
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("devconfigtest: marshal: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("devconfigtest: create dir: %w", err)
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}

// SetLocalConstraints turns local goal and constraint memory on or off for
// the test. The environment can only turn it on, so "off" is a managed file
// that locks it off (the managed-config override is honoured in development
// builds, which every test binary is); "on" points the managed config at a
// file that does not exist and sets the environment switch.
func SetLocalConstraints(t testing.TB, on bool) {
	t.Helper()
	dir := t.TempDir()
	if on {
		t.Setenv(devconfig.EnvManagedConfig, filepath.Join(dir, "absent.json"))
		t.Setenv(devconfig.EnvLocalConstraints, "1")
		return
	}
	path := filepath.Join(dir, "managed-local-off.json")
	body := `{"local_constraints":{"enabled":false},"locked":["local_constraints"]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, path)
	t.Setenv(devconfig.EnvLocalConstraints, "")
	os.Unsetenv(devconfig.EnvLocalConstraints)
}

// ConfirmSecretDetectionOff uses the same approval and seal path as config set.
// The adapter test must have installed its test signer and isolated its home.
func ConfirmSecretDetectionOff(t testing.TB) {
	t.Helper()
	approvalsigtest.Confirmed(t, false)
	t.Setenv(devconfig.EnvSecretDetection, "")
	os.Unsetenv(devconfig.EnvSecretDetection)
	path := filepath.Join(t.TempDir(), "dev.json")
	t.Setenv(devconfig.EnvConfigPath, path)
	u := devconfig.Update{SecretDetection: new(bool)}
	cur := devconfig.DevConfig{}
	items := devconfig.SealItems(path, cur, u.Apply(cur), []string{devconfig.KeySecretDetection})
	seals, err := weakening.NewPlan(items).Execute("")
	if err != nil {
		t.Fatal(err)
	}
	u.Seals = devconfig.SealsUpdate(path, items, seals)
	if err := devconfig.WriteConfig(path, u); err != nil {
		t.Fatal(err)
	}
	if devconfig.ResolveSecretDetection() {
		t.Fatal("confirmed opt-out did not take effect")
	}
}
