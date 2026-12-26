package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
)

func pinKey(b byte) string {
	k := make([]byte, 32)
	for i := range k {
		k[i] = b
	}
	return base64.StdEncoding.EncodeToString(k)
}

// cloudToolInstall is a cloud install of claude-code with a registered agent.
func cloudToolInstall(t *testing.T) string {
	t.Helper()
	home := isolateHomeUnbound(t)
	clearAgentEnv(t)
	cfg := filepath.Join(home, "claude-code", "dev.json")
	if err := devconfig.WriteConfig(cfg, devconfig.Update{AgentID: "a-1"}); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func pinDeps(claimErr error, key *backend.SigningKey, keyErr error) loginDeps {
	return loginDeps{
		agents: func() []registeredAgent { return []registeredAgent{{tool: "claude-code", agentID: "a-1"}} },
		login:  func(context.Context) (string, error) { return "user-jwt", nil },
		nonce:  func(context.Context, string) (string, error) { return "n", nil },
		claim:  func(context.Context, string, string, string) error { return claimErr },
		signingKey: func(_ context.Context, tool string) (*backend.SigningKey, error) {
			if tool != "claude-code" {
				return nil, &backend.APIError{StatusCode: 401}
			}
			return key, keyErr
		},
		org: "acme",
	}
}

func TestClaimAgentsPinsTheOrgSigningKeyOnFirstUse(t *testing.T) {
	cfg := cloudToolInstall(t)
	key := &backend.SigningKey{OrganizationID: "acme", SigningKeyID: "k1", PublicKey: pinKey(1)}

	a, out, errb := testApp(nil)
	if code := a.claimAgents(context.Background(), pinDeps(nil, key, nil)); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	got, _ := devconfig.Load(cfg)
	if got.OrgSigningPubKey != pinKey(1) || got.OrgSigningKeyID != "k1" {
		t.Fatalf("pin = %+v", got)
	}
	if !strings.Contains(out.String(), "pinned your organization's safety-bundle signing key k1") {
		t.Errorf("stdout = %s", out)
	}

	// The same key again is a no-op.
	a, out, _ = testApp(nil)
	if code := a.claimAgents(context.Background(), pinDeps(nil, key, nil)); code != exitOK || strings.Contains(out.String(), "pinned") {
		t.Fatalf("same key: exit=%d stdout=%s", code, out)
	}

	// A different key is refused, and the pin stays.
	other := &backend.SigningKey{OrganizationID: "acme", SigningKeyID: "k2", PublicKey: pinKey(2)}
	a, _, errb = testApp(nil)
	if code := a.claimAgents(context.Background(), pinDeps(nil, other, nil)); code == exitOK ||
		!strings.Contains(errb.String(), "--repin") {
		t.Fatalf("different key: exit=%d stderr=%s", code, errb)
	}
	if got, _ := devconfig.Load(cfg); got.OrgSigningKeyID != "k1" {
		t.Fatalf("a refused key replaced the pin: %+v", got)
	}

	// --repin replaces it.
	d := pinDeps(nil, other, nil)
	d.repin = true
	a, _, errb = testApp(nil)
	if code := a.claimAgents(context.Background(), d); code != exitOK {
		t.Fatalf("repin: exit=%d stderr=%s", code, errb)
	}
	if got, _ := devconfig.Load(cfg); got.OrgSigningKeyID != "k2" || got.OrgSigningPubKey != pinKey(2) {
		t.Fatalf("repin did not replace the pin: %+v", got)
	}
}

func TestClaimAgentsWarnsWhenNoSigningKeyIsConfigured(t *testing.T) {
	cfg := cloudToolInstall(t)
	a, _, errb := testApp(nil)
	if code := a.claimAgents(context.Background(), pinDeps(nil, nil, &backend.APIError{StatusCode: 404})); code != exitOK {
		t.Fatalf("exit = %d; a missing key must warn, not fail", code)
	}
	if !strings.Contains(errb.String(), "no safety-bundle signing key configured") {
		t.Errorf("stderr = %s", errb)
	}
	if got, _ := devconfig.Load(cfg); got.OrgSigningPubKey != "" {
		t.Fatalf("something was pinned: %+v", got)
	}
}

func TestClaimAgentsRefusesAKeyForAnotherOrganization(t *testing.T) {
	cfg := cloudToolInstall(t)
	key := &backend.SigningKey{OrganizationID: "other-org", SigningKeyID: "k1", PublicKey: pinKey(1)}
	a, _, errb := testApp(nil)
	if code := a.claimAgents(context.Background(), pinDeps(nil, key, nil)); code == exitOK ||
		!strings.Contains(errb.String(), "for organization") {
		t.Fatalf("exit=%d stderr=%s", code, errb)
	}
	if got, _ := devconfig.Load(cfg); got.OrgSigningPubKey != "" {
		t.Fatalf("another org's key was pinned: %+v", got)
	}
}

// TestClaimAgentsConflictIsNotOwnership a 409 means another person owns the
// agent: nothing is pinned, the mode is not switched, and the run fails.
func TestClaimAgentsConflictIsNotOwnership(t *testing.T) {
	home := isolateHomeUnbound(t)
	clearAgentEnv(t)
	cfg := filepath.Join(home, "claude-code", "dev.json")
	if err := devconfig.WriteConfig(cfg, devconfig.Update{AgentID: "a-1", Mode: devconfig.ModeStandalone}); err != nil {
		t.Fatal(err)
	}
	key := &backend.SigningKey{OrganizationID: "acme", SigningKeyID: "k1", PublicKey: pinKey(1)}
	a, out, errb := testApp(nil)
	if code := a.claimAgents(context.Background(), pinDeps(&backend.APIError{StatusCode: 409}, key, nil)); code == exitOK {
		t.Fatal("a conflict reported success")
	}
	got, _ := devconfig.Load(cfg)
	if got.Mode != devconfig.ModeStandalone || got.OrgSigningPubKey != "" {
		t.Fatalf("a conflict changed the install: %+v", got)
	}
	if strings.Contains(out.String(), "switched") || !strings.Contains(errb.String(), "owned by someone else") {
		t.Fatalf("stdout=%s stderr=%s", out, errb)
	}
}

func TestAuthRepinNeedsLogin(t *testing.T) {
	a, _, errb := testApp(nil)
	if code := a.run([]string{"auth", "--repin"}); code == exitOK || !strings.Contains(errb.String(), "only meaningful with --login") {
		t.Fatalf("exit=%d stderr=%s", code, errb)
	}
}

// fakeSafetyBackend serves the two routes a sign-in calls, with the
// backend's own auth rules: the claim takes the developer's bearer (plus the
// CSRF pair), and GET /safety-check/bundle/signing-key hashes the bearer and
// looks it up among active agent tokens, so a developer's sign-in token is
// refused there with 401.
func fakeSafetyBackend(t *testing.T, agentKey, org string) *memhttptest.Server {
	t.Helper()
	agentTokens := map[[32]byte]string{sha256.Sum256([]byte(agentKey)): org}
	return memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/auth/csrf":
			w.Header().Set("x-csrf-token", "csrf-value")
			http.SetCookie(w, &http.Cookie{Name: "__Host-openbox.x-csrf-token", Value: "csrf-cookie"})
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/claim"):
			if r.Header.Get("Authorization") != "Bearer user-jwt" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"status":200,"data":{"agent_id":"a","owner_id":"u-1"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/safety-check/bundle/signing-key":
			tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			agentOrg, known := agentTokens[sha256.Sum256([]byte(tok))]
			if !ok || !known {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"message":"agent not authorized"}`))
				return
			}
			_, _ = fmt.Fprintf(w, `{"status":200,"data":{"organization_id":%q,"signing_key_id":"k1","public_key":%q}}`, agentOrg, pinKey(7))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

// TestSigningKeyRouteTakesTheAgentKeyNotTheUserToken pins the auth scheme of
// the signing-key route: the agent's runtime key is accepted, a developer's
// sign-in token is refused.
func TestSigningKeyRouteTakesTheAgentKeyNotTheUserToken(t *testing.T) {
	srv := fakeSafetyBackend(t, "obx_agent_runtime", "acme")
	if _, err := backend.New(srv.URL, "user-jwt", cliClientID).BundleSigningKey(context.Background()); err == nil {
		t.Fatal("the user token was accepted; the fake does not mirror the backend's agent auth")
	}
	key, err := backend.NewAgent(srv.URL, "obx_agent_runtime").BundleSigningKey(context.Background())
	if err != nil || key.OrganizationID != "acme" || key.SigningKeyID != "k1" {
		t.Fatalf("agent key: %+v %v", key, err)
	}
}

// TestAuthLoginPinsWithEachToolsAgentKey runs the production sign-in wiring
// against the fake backend: the claim and the key fetch are real HTTP, only
// the device login and core's nonce are stubbed. The pin lands.
func TestAuthLoginPinsWithEachToolsAgentKey(t *testing.T) {
	home, _ := runStandaloneInit(t, "claude-code")
	registerOverStandalone(t, home, "claude-code")
	srv := fakeSafetyBackend(t, fakecore.APIKey(), "acme")

	a, _, errb := testApp(nil)
	d := cloudLoginDeps(a, srv.URL, "acme", false)
	if _, err := d.signingKey(t.Context(), "claude-code"); !errors.Is(err, devconfig.ErrEnrollment) {
		t.Fatal("accepted a foreign backend", err)
	}
	if err := devconfig.WriteConfig(filepath.Join(home, "claude-code", "dev.json"), devconfig.Update{BackendURL: srv.URL}); err != nil {
		t.Fatal(err)
	}
	d.login = func(context.Context) (string, error) { return "user-jwt", nil }
	d.nonce = func(context.Context, string) (string, error) { return "n", nil }
	if code := a.claimAgents(context.Background(), d); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	got, err := devconfig.Load(filepath.Join(home, "claude-code", "dev.json"))
	if err != nil || got.OrgSigningPubKey != pinKey(7) || got.OrgSigningKeyID != "k1" {
		t.Fatalf("pin = %+v %v", got, err)
	}
}

// TestAuthLoginARefusedAgentKeyIsAnError a 401 on the key fetch fails the
// run and points at doctor; nothing is pinned.
func TestAuthLoginARefusedAgentKeyIsAnError(t *testing.T) {
	cfg := cloudToolInstall(t)
	a, _, errb := testApp(nil)
	if code := a.claimAgents(context.Background(), pinDeps(nil, nil, &backend.APIError{StatusCode: 401})); code == exitOK {
		t.Fatal("a refused agent key reported success")
	}
	if !strings.Contains(errb.String(), "HTTP 401") || !strings.Contains(errb.String(), "openbox doctor") {
		t.Fatalf("stderr = %s", errb)
	}
	if got, _ := devconfig.Load(cfg); got.OrgSigningPubKey != "" {
		t.Fatalf("something was pinned: %+v", got)
	}
}

// TestClaimAgentsWrongOrgKeyKeepsTheMode a key for another organization is
// an error, and the tool it was served to stays standalone.
func TestClaimAgentsWrongOrgKeyKeepsTheMode(t *testing.T) {
	home := isolateHomeUnbound(t)
	clearAgentEnv(t)
	cfg := filepath.Join(home, "claude-code", "dev.json")
	if err := devconfig.WriteConfig(cfg, devconfig.Update{AgentID: "a-1", Mode: devconfig.ModeStandalone}); err != nil {
		t.Fatal(err)
	}
	key := &backend.SigningKey{OrganizationID: "other-org", SigningKeyID: "k1", PublicKey: pinKey(1)}
	a, out, errb := testApp(nil)
	if code := a.claimAgents(context.Background(), pinDeps(nil, key, nil)); code == exitOK {
		t.Fatal("a wrong-org key reported success")
	}
	got, _ := devconfig.Load(cfg)
	if got.Mode != devconfig.ModeStandalone || got.OrgSigningPubKey != "" {
		t.Fatalf("a wrong-org key changed the install: %+v", got)
	}
	if strings.Contains(out.String(), "switched") || !strings.Contains(errb.String(), "mode is unchanged") {
		t.Fatalf("stdout=%s stderr=%s", out, errb)
	}
}
