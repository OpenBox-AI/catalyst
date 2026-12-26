package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/providerruntime"
)

type runtimeOfflineTransport struct{}

func (runtimeOfflineTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("test connection unavailable")
}

func pinDesktopManifest(t *testing.T) {
	t.Helper()
	target := providerruntime.Target(runtime.GOOS, runtime.GOARCH)
	if target == "" {
		t.Skip("no desktop runtime manifest for this target")
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "providerruntime", "manifests", target+".json"))
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(raw)
	pin := devconfig.ProviderRuntimeManifestSHA256
	devconfig.ProviderRuntimeManifestSHA256 = hex.EncodeToString(hash[:])
	t.Cleanup(func() { devconfig.ProviderRuntimeManifestSHA256 = pin })
}

func TestSetupRuntimeUsesVersionedProgressAndStatus(t *testing.T) {
	pinDesktopManifest(t)
	t.Setenv(devconfig.EnvHome, t.TempDir())
	transport := http.DefaultTransport
	http.DefaultTransport = runtimeOfflineTransport{}
	t.Cleanup(func() { http.DefaultTransport = transport })

	a, out, errOut := testApp(nil)
	a.stdin = strings.NewReader(`{"action":"install","provider":"claude-code"}`)
	if code := a.run([]string{"setup", "runtime", "--json"}); code == exitOK || !strings.Contains(errOut.String(), "couldn't reach") {
		t.Fatalf("offline install = %d, %s", code, errOut)
	}
	var progress struct {
		Schema          int    `json:"schema_version"`
		Event           string `json:"event"`
		Provider        string `json:"provider"`
		Received, Total int64
	}
	if err := json.Unmarshal(out.Bytes(), &progress); err != nil || progress.Schema != 1 ||
		progress.Event != "progress" || progress.Provider != "claude-code" || progress.Received != 0 || progress.Total == 0 {
		t.Fatalf("progress = %+v, %v (%s)", progress, err, out)
	}

	a, out, errOut = testApp(nil)
	a.stdin = strings.NewReader(`{"action":"status","provider":"claude-code"}`)
	if code := a.run([]string{"setup", "runtime", "--json"}); code != exitOK {
		t.Fatalf("runtime status = %d, %s", code, errOut)
	}
	var status struct {
		Schema int `json:"schema_version"`
		providerruntime.Status
	}
	if err := json.Unmarshal(out.Bytes(), &status); err != nil || status.Schema != 1 ||
		status.State != "missing" || status.Installed || status.Version == "" || status.Size != progress.Total {
		t.Fatalf("status = %+v, %v (%s)", status, err, out)
	}
}

func TestSetupRuntimeRejectsUnknownRequest(t *testing.T) {
	for _, input := range []string{
		`{"action":"install","provider":"other"}`,
		`{"action":"delete","provider":"codex"}`,
		`{"action":"status","provider":"muse","url":"ignored"}`,
		`{"action":"status","provider":"muse"}{}`,
	} {
		if _, err := readSetupRuntime(strings.NewReader(input)); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
}

func TestWorkspaceRuntimeInspectionHasNoExecutableOverride(t *testing.T) {
	for _, provider := range []string{"codex", "claude-code", "muse"} {
		if _, err := readSetupRuntime(strings.NewReader(`{"action":"inspect","provider":"` + provider + `"}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := readSetupRuntime(strings.NewReader(`{"action":"inspect","provider":"` + provider + `","executable":"unsafe"}`)); err == nil {
			t.Fatal("accepted executable override")
		}
	}
}
