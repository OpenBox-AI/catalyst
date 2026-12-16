package safetyhook

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// signedLocks is the canonical JSON the backend's bundle service serves,
// signed over the literal independently of the Go verifier.
func signedLocks(key ed25519.PrivateKey, locks string) []byte {
	body := `{"block_list":null,"corpus_diff":null,"locks":` + locks + `,"mal_index":null,"organization_id":"demo","schema":1}`
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(body)))
	return []byte(body[:len(body)-1] + `,"signature":"` + signature + `","signing_key_id":"pin-1"}`)
}

// bundleServer serves the bundle for the current phase: 0 a signed floor,
// 1 a signed empty bundle, anything else an outage.
type bundleServer struct {
	hits, phase atomic.Int32
	url         string
}

func newBundleServer(t *testing.T, floor, empty []byte) *bundleServer {
	t.Helper()
	b := &bundleServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.hits.Add(1)
		if r.URL.Path != "/safety-check/bundle" || r.Header.Get("Authorization") != "Bearer test-only" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch b.phase.Load() {
		case 0:
			_, _ = w.Write(floor)
		case 1:
			_, _ = w.Write(empty)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(srv.Close)
	b.url = srv.URL
	return b
}

// lockEnv is an enrolled cloud-mode Claude Code hook pointed at backendURL,
// with no signing key pinned yet. It returns the safety directory.
func lockEnv(t *testing.T, backendURL string) string {
	t.Helper()
	home := t.TempDir()
	release, err := devconfig.BindProvider("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	t.Setenv(devconfig.EnvConfigPath, filepath.Join(home, "dev.json"))
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(home, "no-managed-config"))
	t.Setenv(devconfig.EnvBackendURL, backendURL)
	t.Setenv(devconfig.EnvAgentID, "64cfa222-2164-463c-aa4d-011f211d1988")
	t.Setenv(devconfig.EnvAPIKeyDirect, "test-only")
	t.Setenv(devconfig.EnvWorkloadPrivateKey, "test-only")
	t.Setenv(devconfig.EnvOrganization, "demo")
	t.Setenv(devconfig.EnvOrgSigningPubKey, "")
	t.Setenv(devconfig.EnvOrgSigningKeyID, "")
	for _, k := range []string{"OPENBOX_SAFETY_ENABLED", "OPENBOX_SAFETY_PRESET", "OPENBOX_SAFETY_DIR"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	t.Cleanup(func() {
		settings.RegisterLockSource(nil)
		hookflow.RegisterTeamBlockList(nil)
		hookflow.RegisterBundlePosture(nil)
	})
	return store.Dir(home)
}

func pin(t *testing.T, pub ed25519.PublicKey) {
	t.Helper()
	t.Setenv(devconfig.EnvOrgSigningPubKey, base64.StdEncoding.EncodeToString(pub))
	t.Setenv(devconfig.EnvOrgSigningKeyID, "pin-1")
}

func resolveMode(t *testing.T, dir, check string) (string, string) {
	t.Helper()
	s, err := settings.Resolve(dir)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	return s.Mode(check), s.CheckSources[check]
}

// The team's signed locks reach the resolver as floors: a lock raises a
// check, a lock below the preset never lowers one, a fresh cache is not
// re-fetched, an outage keeps the last verified floor, a new signed bundle
// can lift it, and a tampered cache is never trusted.
func TestTeamLocksTightenAndRefresh(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	floor := signedLocks(key, `[{"check":"secret_in_tool_call","mode":"monitor"},{"check":"personal_data","mode":"enforce"}]`)
	srv := newBundleServer(t, floor, signedLocks(key, `[]`))
	dir := lockEnv(t, srv.url)
	// The developer raised secret_in_tool_call to Block; a lock below it never lowers it.
	settingstest.Save(t, dir, settings.File{Version: settings.FileVersion, Checks: map[string]string{"secret_in_tool_call": settings.Enforce}})
	logger := log.New(io.Discard, "", 0)
	ctx := context.Background()

	if locks, err := TeamLocks(ctx, logger); err != nil || locks != nil || srv.hits.Load() != 0 {
		t.Fatalf("no pinned key: locks=%v err=%v requests=%d, want none and no fetch", locks, err, srv.hits.Load())
	}
	pin(t, pub)
	Register(logger, time.Now().Add(5*time.Second))

	mode := func(check, want, wantSource string) {
		t.Helper()
		got, source := resolveMode(t, dir, check)
		if got != want || (wantSource != "" && source != wantSource) {
			t.Fatalf("%s = %s (%s), want %s (%s)", check, got, source, want, wantSource)
		}
	}
	mode("personal_data", settings.Enforce, settings.SourceServerLock)
	mode("personal_data", settings.Enforce, settings.SourceServerLock)
	mode("secret_in_tool_call", settings.Enforce, settings.SourceFile)
	if srv.hits.Load() != 1 {
		t.Fatalf("a fresh verified bundle caused %d requests, want 1", srv.hits.Load())
	}
	files, err := filepath.Glob(filepath.Join(dir, "bundle", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("cache paths: %v %v", files, err)
	}
	age := func() {
		t.Helper()
		stale := time.Now().Add(-2 * refreshInterval)
		if err := os.Chtimes(files[0], stale, stale); err != nil {
			t.Fatal(err)
		}
	}

	age()
	srv.phase.Store(2)
	mode("personal_data", settings.Enforce, settings.SourceServerLock) // an outage keeps the verified floor
	srv.phase.Store(1)
	mode("personal_data", settings.Monitor, settings.SourcePreset) // a new signed bundle lifts it

	srv.phase.Store(2)
	if err := os.WriteFile(files[0], []byte(strings.Replace(string(floor), `"personal_data","mode":"enforce"`, `"personal_data","mode":"monitor"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := TeamLocks(ctx, logger); err == nil {
		t.Fatal("trusted a tampered cache while the backend was unavailable")
	}
	// The resolver fails open on a lock source error: the layers below decide.
	mode("personal_data", settings.Monitor, settings.SourcePreset)

	if _, err := verifyBundle(floor, "other-org", "pin-1", pub); err == nil {
		t.Fatal("accepted another organization's signed bundle")
	}
	if _, err := verifyBundle(floor, "demo", "other-key", pub); err == nil {
		t.Fatal("accepted a different signing key id")
	}
}

// Standalone registers no lock source, so a pinned key never causes a fetch.
func TestRegisterStandaloneFetchesNothing(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srv := newBundleServer(t, signedLocks(key, `[{"check":"personal_data","mode":"enforce"}]`), nil)
	dir := lockEnv(t, srv.url)
	pin(t, pub)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)

	Register(log.New(io.Discard, "", 0), time.Now().Add(5*time.Second))
	if got, source := resolveMode(t, dir, "personal_data"); got != settings.Monitor || source == settings.SourceServerLock {
		t.Fatalf("personal_data = %s (%s), want the preset in standalone", got, source)
	}
	// Even a cloud resolution afterwards has no source: Register stored none.
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	if got, source := resolveMode(t, dir, "personal_data"); got != settings.Monitor || source == settings.SourceServerLock {
		t.Fatalf("personal_data = %s (%s), want no server lock registered by a standalone hook", got, source)
	}
	if srv.hits.Load() != 0 {
		t.Fatalf("standalone fetched the team bundle %d time(s)", srv.hits.Load())
	}
	if _, err := os.Stat(filepath.Join(dir, "bundle")); err == nil {
		t.Fatal("standalone created the bundle cache")
	}
}
