package hookflow

import (
	"bytes"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// standaloneEnv puts the process in standalone mode with an empty OpenBox
// home and a dev.json that carries no server coordinates.
func standaloneEnv(t *testing.T) string {
	t.Helper()
	isolateConfig(t)
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "absent.json"))
	return home
}

func TestResolveIdentityStandaloneReadsTheLocalIdentity(t *testing.T) {
	home := standaloneEnv(t)
	want, err := identity.Ensure(home)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ResolveIdentity()
	if err != nil {
		t.Fatalf("ResolveIdentity: %v", err)
	}
	if got.DeveloperDID != want.DeveloperDID {
		t.Fatalf("developer DID = %q, want the local identity's %q", got.DeveloperDID, want.DeveloperDID)
	}
	if got.HasDeveloperDID() {
		t.Fatal("a local DID must never pass as a wire DID")
	}
}

func TestResolveIdentityStandaloneWithoutIdentityFailsAndCreatesNothing(t *testing.T) {
	home := standaloneEnv(t)
	if _, err := ResolveIdentity(); err == nil {
		t.Fatal("ResolveIdentity with no identity.json succeeded; want an error")
	}
	if _, err := os.Stat(identity.Path(home)); !os.IsNotExist(err) {
		t.Fatalf("the hook path created %s (stat err %v)", identity.Path(home), err)
	}
}

func TestResolveCredentialsStandaloneHasNoServer(t *testing.T) {
	home := standaloneEnv(t)
	if _, err := identity.Ensure(home); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveCredentials(); !errors.Is(err, errStandaloneNoServer) {
		t.Fatalf("ResolveCredentials err = %v, want errStandaloneNoServer", err)
	}
	if _, err := NewEvaluator(provider.HookCeiling{}).NewClient(nil); !errors.Is(err, errStandaloneNoServer) {
		t.Fatalf("evaluator client err = %v, want errStandaloneNoServer", err)
	}
}

func TestResolveHookIdentityStandaloneMintsWhenMissing(t *testing.T) {
	home := standaloneEnv(t)
	got, err := ResolveHookIdentity()
	if err != nil {
		t.Fatalf("ResolveHookIdentity: %v", err)
	}
	want, err := identity.Load(home)
	if err != nil || got.DeveloperDID != want.DeveloperDID {
		t.Fatalf("minted %q, file holds %+v (%v)", got.DeveloperDID, want, err)
	}
	again, _ := ResolveHookIdentity()
	if again.DeveloperDID != got.DeveloperDID {
		t.Fatal("a second resolve minted a different identity")
	}
}

func TestResolveHookIdentityStandaloneReplacesACorruptFile(t *testing.T) {
	home := standaloneEnv(t)
	p := identity.Path(home)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	for i, body := range []string{"{corrupt-1", `{"developer_did":"did:aip:not-local","agent_id":"a"}`} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveHookIdentity(); err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		if _, err := identity.Load(home); err != nil {
			t.Fatalf("round %d: corrupt identity not replaced: %v", i, err)
		}
	}
	if raw, _ := os.ReadFile(p + ".bak"); string(raw) != "{corrupt-1" {
		t.Fatalf(".bak = %q; the first corrupt file must be kept", raw)
	}
	matches, _ := filepath.Glob(p + ".bak.*")
	if len(matches) != 1 {
		t.Fatalf("second backup = %v; an existing .bak must not be overwritten", matches)
	}
}

func TestResolveHookIdentityCloudClassifiesTheFailure(t *testing.T) {
	isolateConfig(t)
	t.Setenv(devconfig.EnvHome, t.TempDir())
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv(devconfig.EnvAgentID, "")
	t.Setenv(devconfig.EnvMode, "")
	if _, err := ResolveHookIdentity(); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("no dev.json: err = %v, want ErrNotInstalled", err)
	}
	if err := os.WriteFile(os.Getenv(devconfig.EnvConfigPath), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveHookIdentity(); err == nil || errors.Is(err, ErrNotInstalled) {
		t.Fatalf("dev.json without an agent: err = %v, want an identity error that is not ErrNotInstalled", err)
	}
}

func TestDenyUnidentifiedWritesTheIdentityDeny(t *testing.T) {
	isolateConfig(t)
	var out bytes.Buffer
	DenyUnidentified(log.New(io.Discard, "", 0), &out, SafetyInput{Contract: denyContract{}})
	if !strings.Contains(out.String(), IdentityUnavailableText) || !strings.Contains(out.String(), `"deny"`) || strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("deny line = %q", out.String())
	}
}

// A broken managed config forces cloud mode; the identity deny names the file
// so the developer knows what to fix.
func TestUnidentifiedTextNamesABrokenManagedConfig(t *testing.T) {
	managed := filepath.Join(t.TempDir(), "managed.json")
	t.Setenv(devconfig.EnvManagedConfig, managed)
	if got := UnidentifiedText(); got != IdentityUnavailableText {
		t.Fatalf("no managed file: %q", got)
	}
	if err := os.WriteFile(managed, []byte(`{"safety":"on"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := UnidentifiedText(); !strings.Contains(got, managed) || !strings.Contains(got, "openbox doctor") {
		t.Fatalf("broken managed file: %q", got)
	}
}
