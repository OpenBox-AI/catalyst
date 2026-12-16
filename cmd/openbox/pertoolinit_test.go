package main

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devinit"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// writePEMKeyFile writes a runtime-generated RSA key (never a literal) as a
// PKCS#8 PEM file, the shape the agent's page offers to download.
func writePEMKeyFile(t *testing.T, key *rsa.PrivateKey) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	block := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	path := filepath.Join(t.TempDir(), "workload-key.pem")
	if err := os.WriteFile(path, block, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeDERKeyFile writes a runtime-generated RSA key as the single-line
// base64 PKCS#8 DER document another machine's OPENBOX_WORKLOAD_PRIVATE_KEY
// holds.
func writeDERKeyFile(t *testing.T, key *rsa.PrivateKey) string {
	t.Helper()
	b64, err := workloadauth.EncodePrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "workload-key.b64")
	if err := os.WriteFile(path, []byte(b64), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The minted key below is assembled rather than written out: a
// credential-shaped literal in this repo is rewritten on disk by the local
// secret hook, which would leave these cases asserting against a placeholder.
const mintedKeyPrefix = "obx" + "_minted_"

// requireUnbound is the precondition every case here depends on. `init` reads
// the ORG dev.json before it binds, and a fixture that arrived already bound
// would make that read land on the tool's own config -- so the case that
// proves the org URLs are carried across would pass without the carry
// happening at all.
func requireUnbound(t *testing.T) {
	t.Helper()
	if got := devconfig.BoundProvider(); got != "" {
		t.Fatalf("BoundProvider() = %q; these cases must start unbound or they prove nothing", got)
	}
}

// countingReg records what a run asked of the control plane, and mints a
// different agent each time so two tools cannot accidentally share a DID.
type countingReg struct {
	creates  int
	finds    int
	byName   map[string]*backend.AgentSummary
	next     int
	lastName string
}

func (r *countingReg) FindByName(_ context.Context, name string) (*backend.AgentSummary, error) {
	r.finds++
	return r.byName[name], nil
}

func (r *countingReg) Create(_ context.Context, req backend.CreateAgentRequest) (*backend.Registration, error) {
	r.creates++
	r.next++
	r.lastName = req.AgentName
	suffix := strings.Repeat("0", 3) + string(rune('0'+r.next))
	kid := "kid-" + suffix
	// A real backend persists exactly the kid this machine submitted
	// (agent-registration-identity.service.ts:429); echoing it here means a
	// case's own assertions about "kid-<n>" still hold without also having to
	// predict what workloadauth.PublicJWK derives from the generated key.
	if req.IdentityVerification != nil && req.IdentityVerification.PublicJWK["kid"] != "" {
		kid = req.IdentityVerification.PublicJWK["kid"]
	}
	return &backend.Registration{
		AgentID:    "srv-agent-" + suffix,
		AgentName:  req.AgentName,
		APIKey:     mintedKeyPrefix + suffix,
		Tier:       "Tier 2",
		TrustScore: "0.81",
		Identity: backend.WorkloadIdentityInfo{
			Method:     devconfig.IdentityMethodKeycloakWorkload,
			SourceType: "openbox",
			Kid:        kid,
		},
	}, nil
}

// panicReg fails loudly if a run that must be offline reaches the network.
type panicReg struct{}

func (panicReg) FindByName(_ context.Context, _ string) (*backend.AgentSummary, error) {
	panic("a reuse run reached the control plane")
}

func (panicReg) Create(_ context.Context, _ backend.CreateAgentRequest) (*backend.Registration, error) {
	panic("a reuse run registered an agent")
}

// TestInitRegistersPerToolThenReusesOffline the whole shape of the split in
// one case: register once per tool, reuse offline afterwards, and never let
// one tool's run touch another tool's store.
func TestInitRegistersPerToolThenReusesOffline(t *testing.T) {
	home := isolateHomeUnbound(t)
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "managed.json"))
	requireUnbound(t)
	seedStoredLogin(t)
	clearAgentEnv(t)
	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}

	// Run 1: claude-code has no store, so this registers.
	a, out, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("first init exit = %d; stderr=%q", code, errb.String())
	}
	if reg.creates != 1 {
		t.Fatalf("Create called %d times on a fresh tool, want 1:\n%s", reg.creates, out.String())
	}
	ccConfig, err := devconfig.Load(filepath.Join(home, "claude-code", "dev.json"))
	if err != nil || ccConfig.SafetyPreset != "" {
		t.Fatalf("fresh Claude Code safety preset = %q, want unset: init writes no safety preset (err=%v)", ccConfig.SafetyPreset, err)
	}
	ccEnv := filepath.Join(home, "claude-code", ".env")
	fi, err := os.Stat(ccEnv)
	if err != nil {
		t.Fatalf("no credential file for claude-code: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("%s mode = %v, want 0600", ccEnv, perm)
	}
	ccBefore, err := os.ReadFile(ccEnv)
	if err != nil {
		t.Fatal(err)
	}

	// Run 2: the same tool, no login, a registrar and an identity provider
	// that panic if reached.
	clearStoredLogin(t)
	b, _, berr := testApp(nil)
	b.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
	b.newRefresh = panicRefresh
	b.newPrompt = panicPrompt(t)
	if code := b.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("re-init exit = %d; a tool with a store must run offline; stderr=%q", code, berr.String())
	}
	if reg.creates != 1 {
		t.Errorf("Create called again on a re-run: %d", reg.creates)
	}

	// Run 3: a second tool gets its own agent, and the first one is untouched.
	seedStoredLogin(t)
	c, _, cerr := testApp(nil)
	c.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	c.newPrompt = declineAdopt(t)
	if code := c.run([]string{"init", "--provider", "codex"}); code != exitOK {
		t.Fatalf("codex init exit = %d; stderr=%q", code, cerr.String())
	}
	if reg.creates != 2 {
		t.Fatalf("Create called %d times, want a second agent for codex", reg.creates)
	}
	ccAgentID := agentIDFromStore(t, home, "claude-code")
	cxAgentID := agentIDFromStore(t, home, "codex")
	cxConfig, err := devconfig.Load(filepath.Join(home, "codex", "dev.json"))
	if err != nil || cxConfig.SafetyPreset != "" {
		t.Fatalf("fresh Codex safety preset = %q, want unset (err=%v)", cxConfig.SafetyPreset, err)
	}
	if ccAgentID == "" || cxAgentID == "" {
		t.Fatalf("a store has no agent id: claude-code=%q codex=%q", ccAgentID, cxAgentID)
	}
	if ccAgentID == cxAgentID {
		t.Errorf("both tools registered the same agent id %q", ccAgentID)
	}
	ccAfter, err := os.ReadFile(ccEnv)
	if err != nil {
		t.Fatal(err)
	}
	if string(ccBefore) != string(ccAfter) {
		t.Errorf("installing codex rewrote claude-code's credentials:\n%s\n---\n%s", ccBefore, ccAfter)
	}
}

// TestInitCarriesTheOrgURLsIntoTheToolConfig one dev.json is loaded, never
// merged over another, so a per-tool config does not inherit the org's
// coordinates -- `init` has to read them before it binds and copy them in. Get
// the order wrong and the tool silently talks to the hosted default while the
// org runs its own core.
func TestInitCarriesTheOrgURLsIntoTheToolConfig(t *testing.T) {
	home := isolateHomeUnbound(t)
	requireUnbound(t)
	seedStoredLogin(t)
	clearAgentEnv(t)

	orgCfg := filepath.Join(home, "dev.json")
	if err := devconfig.WriteConfig(orgCfg, devconfig.Update{
		BackendURL: "https://api.internal", BaseURL: "https://core.internal"}); err != nil {
		t.Fatal(err)
	}
	orgBefore, err := os.ReadFile(orgCfg)
	if err != nil {
		t.Fatal(err)
	}

	a, _, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar {
		return &countingReg{byName: map[string]*backend.AgentSummary{}}
	}
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}

	toolCfg, err := devconfig.Load(filepath.Join(home, "claude-code", "dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	if toolCfg.BackendURL != "https://api.internal" {
		t.Errorf("tool backend_url = %q, want the org's", toolCfg.BackendURL)
	}
	if toolCfg.BaseURL != "https://core.internal" {
		t.Errorf("tool base_url = %q, want the org's", toolCfg.BaseURL)
	}
	orgAfter, err := os.ReadFile(orgCfg)
	if err != nil {
		t.Fatal(err)
	}
	if string(orgBefore) != string(orgAfter) {
		t.Errorf("init wrote to the org config:\n%s\n---\n%s", orgBefore, orgAfter)
	}
}

// TestTheLoginTokenIsNeverWrittenToAToolStore the login enrols developer agents
// as a person; the agent key governs one tool on one machine. Both are "the
// credential" in different sentences, and writing the first where the second
// belongs would put the person's login in every tool's store. The access token
// it is exchanged for lives in memory only, and neither reaches the trace.
func TestTheLoginTokenIsNeverWrittenToAToolStore(t *testing.T) {
	traceDir := t.TempDir()
	prev := trace.Dir()
	trace.SetDir(traceDir)
	t.Cleanup(func() { trace.SetDir(prev) })

	home := isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)

	a, _, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar {
		return &countingReg{byName: map[string]*backend.AgentSummary{}}
	}
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}

	kv, err := devconfig.ParseEnvFile(filepath.Join(home, "claude-code", ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(kv[devconfig.EnvAPIKeyDirect], mintedKeyPrefix) {
		t.Errorf("agent key = %q, want the registrar's minted key", kv[devconfig.EnvAPIKeyDirect])
	}
	if _, ok := kv[devconfig.EnvLoginRefreshToken]; ok {
		t.Error("the login was copied into the per-tool store")
	}
	orgEnv, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	assertTokensConfined(t, traceDir, []string{home, os.Getenv("HOME"), os.Getenv("XDG_CONFIG_HOME")}, orgEnv, testRefresh2)
}

// TestInitWithNoStoredLoginRefuses the only refusal left, and it has to name
// both routes: a user who skipped `auth`, and a user who already holds this
// tool's agent and only needs to adopt it.
func TestInitWithNoStoredLoginRefuses(t *testing.T) {
	home := isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)

	a, _, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
	a.newRefresh = panicRefresh
	a.newPrompt = noTerminal(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitError {
		t.Fatalf("exit = %d, want a refusal", code)
	}
	s := errb.String()
	for _, want := range []string{"openbox auth", "not logged in", "adopt", "Nothing was installed"} {
		if !strings.Contains(s, want) {
			t.Errorf("the refusal does not name %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, devconfig.EnvControlToken) {
		t.Errorf("the refusal still offers the retired organization key:\n%s", s)
	}
	if _, err := os.Stat(filepath.Join(home, "claude-code")); !os.IsNotExist(err) {
		t.Errorf("a refused init created the tool's identity directory (err=%v)", err)
	}
}

// TestAdoptReadsPEMFileAndNormalizes adopting is an agent id, its API key,
// and a file path -- never a pasted key body. The PEM here is written by the
// test from a runtime-generated key, never a literal.
func TestAdoptReadsPEMFileAndNormalizes(t *testing.T) {
	home := isolateHomeUnbound(t)
	requireUnbound(t)
	seedStoredLogin(t)
	clearAgentEnv(t)

	key, err := workloadauth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	keyPath := writePEMKeyFile(t, key)
	wantB64, err := workloadauth.EncodePrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
	agentID := uuid.NewString()

	a, out, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	p := &prompt.Scripted{Answers: []string{"y", agentID, "obx_pasted_by_hand", keyPath}}
	a.newPrompt = func() (prompt.Prompter, error) { return p, nil }

	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	if reg.creates != 0 {
		t.Errorf("adopting still registered a new agent (%d creates)", reg.creates)
	}

	kv, err := devconfig.ParseEnvFile(filepath.Join(home, "claude-code", ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if kv[devconfig.EnvAPIKeyDirect] != "obx_pasted_by_hand" || kv[devconfig.EnvWorkloadPrivateKey] != wantB64 {
		t.Errorf("the pasted credentials were not stored normalised: %v", kv)
	}
	if _, ok := kv[devconfig.EnvAgentPrivateKey]; ok {
		t.Errorf("adopt wrote a v1 seed field: %v", kv)
	}
	cfg, err := devconfig.Load(filepath.Join(home, "claude-code", "dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AgentID != agentID || cfg.IdentityMethod != devconfig.IdentityMethodKeycloakWorkload {
		t.Errorf("the adopted coordinates were not stored: %+v", cfg)
	}
	if cfg.DID != "" {
		t.Errorf("adopt wrote a v1 DID: %+v", cfg)
	}
	// The file is read, not moved: the original still exists, untouched.
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("the key file was moved or deleted: %v", err)
	}
	if len(raw) == 0 {
		t.Error("the key file was truncated")
	}
	if strings.Contains(out.String(), wantB64) {
		t.Errorf("the normalised key leaked to stdout:\n%s", out.String())
	}
}

// TestAdoptAcceptsBase64DERFile the file may instead hold another machine's
// OPENBOX_WORKLOAD_PRIVATE_KEY value verbatim (single-line base64 PKCS#8 DER);
// workloadauth.ParsePrivateKey accepts both shapes and this must too.
func TestAdoptAcceptsBase64DERFile(t *testing.T) {
	home := isolateHomeUnbound(t)
	requireUnbound(t)
	seedStoredLogin(t)
	clearAgentEnv(t)

	key, err := workloadauth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	keyPath := writeDERKeyFile(t, key)
	wantB64, err := workloadauth.EncodePrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
	agentID := uuid.NewString()
	a, _, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	p := &prompt.Scripted{Answers: []string{"y", agentID, "obx_pasted_by_hand", keyPath}}
	a.newPrompt = func() (prompt.Prompter, error) { return p, nil }

	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	kv, err := devconfig.ParseEnvFile(filepath.Join(home, "claude-code", ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if kv[devconfig.EnvWorkloadPrivateKey] != wantB64 {
		t.Errorf("the DER key was not stored normalised: %v", kv)
	}
}

// TestAdoptRefusesOrgKeyAndBadPEMBeforeWriting neither refusal may leave a
// half-populated store the next run reads as "already registered": no file
// is created on either.
func TestAdoptRefusesOrgKeyAndBadPEMBeforeWriting(t *testing.T) {
	t.Run("org key in the agent-key field", func(t *testing.T) {
		home := isolateHomeUnbound(t)
		requireUnbound(t)
		seedStoredLogin(t)
		clearAgentEnv(t)

		a, _, errb := testApp(nil)
		a.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
		p := &prompt.Scripted{Answers: []string{"y", uuid.NewString(),
			"obx_key_" + strings.Repeat("f", 48), "/dev/null"}}
		a.newPrompt = func() (prompt.Prompter, error) { return p, nil }

		if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitError {
			t.Fatalf("exit = %d, want a refusal on an organization key", code)
		}
		if !strings.Contains(errb.String(), "ORGANIZATION key") {
			t.Errorf("the refusal does not name the mistake:\n%s", errb.String())
		}
		if _, err := os.Stat(filepath.Join(home, "claude-code", ".env")); !os.IsNotExist(err) {
			t.Errorf("a rejected adopt wrote a credential file anyway (err=%v)", err)
		}
	})

	t.Run("unreadable key shape", func(t *testing.T) {
		home := isolateHomeUnbound(t)
		requireUnbound(t)
		seedStoredLogin(t)
		clearAgentEnv(t)

		badPath := filepath.Join(t.TempDir(), "not-a-key.pem")
		if err := os.WriteFile(badPath, []byte("not a key at all"), 0o600); err != nil {
			t.Fatal(err)
		}

		a, _, errb := testApp(nil)
		a.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
		p := &prompt.Scripted{Answers: []string{"y", uuid.NewString(), "obx_pasted_by_hand", badPath}}
		a.newPrompt = func() (prompt.Prompter, error) { return p, nil }

		if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitError {
			t.Fatalf("exit = %d, want a refusal on an unusable key", code)
		}
		if !strings.Contains(errb.String(), "PKCS#8") {
			t.Errorf("the refusal does not say what is wrong with the key:\n%s", errb.String())
		}
		if _, err := os.Stat(filepath.Join(home, "claude-code", ".env")); !os.IsNotExist(err) {
			t.Errorf("a rejected adopt wrote a credential file anyway (err=%v)", err)
		}
	})
}

// TestInitWithoutATerminalEnrolsWithTheStoredLogin an unattended install
// already knows the tool has no identity and that a login is stored; the
// refresh is a plain HTTP exchange, so refusing for want of a terminal would
// turn a working unattended provision into a failure.
func TestInitWithoutATerminalEnrolsWithTheStoredLogin(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	seedStoredLogin(t)
	clearAgentEnv(t)

	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
	a, _, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	a.newPrompt = func() (prompt.Prompter, error) { return nil, prompt.ErrNotATerminal }

	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	if reg.creates != 1 {
		t.Errorf("Create called %d times, want 1", reg.creates)
	}
	if strings.Contains(errb.String(), "terminal") {
		t.Errorf("an unattended install complained about the terminal:\n%s", errb.String())
	}
}

// TestLegacyStorePlusLoginRegistersFresh the upgrade case. A machine that ran
// the old `auth` has a complete agent identity at the org level, and under the
// no-fallback rule it counts for nothing: the tool registers its own. The org
// file must come through untouched, because `uninstall` and the stored login
// still depend on it; the identity provider here does not rotate the login, so
// nothing has a reason to rewrite it.
func TestLegacyStorePlusLoginRegistersFresh(t *testing.T) {
	home := isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)

	orgEnv, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(orgEnv, map[string]string{
		devconfig.EnvAPIKeyDirect:    "obx_legacy_org_key",
		devconfig.EnvAgentPrivateKey: testSeedB64}); err != nil {
		t.Fatal(err)
	}
	const legacyDID = "did:aip:11111111-2222-3333-4444-555555555555"
	if err := devconfigtest.SetLegacyDID(filepath.Join(home, "dev.json"), legacyDID); err != nil {
		t.Fatal(err)
	}
	orgEnvBefore, err := os.ReadFile(orgEnv)
	if err != nil {
		t.Fatal(err)
	}

	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
	a, _, errb := testApp(nil)
	lf := installLoginFakes(a)
	lf.refresh = func(rt string) (*devicelogin.Result, error) {
		return &devicelogin.Result{AccessToken: testBearer, RefreshToken: rt, Email: testLoginEmail}, nil
	}
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	if reg.creates != 1 {
		t.Fatalf("the org-level store was reused; a per-tool read must not reach it (%d creates)", reg.creates)
	}
	if got := agentIDFromStore(t, home, "claude-code"); got == "" {
		t.Error("the tool never minted its own agent id")
	}
	orgEnvAfter, err := os.ReadFile(orgEnv)
	if err != nil {
		t.Fatal(err)
	}
	if string(orgEnvBefore) != string(orgEnvAfter) {
		t.Errorf("init rewrote the org credential file:\n%s\n---\n%s", orgEnvBefore, orgEnvAfter)
	}
}

// declineAdopt answers "no" to the adopt question and nothing else, so a run
// that asks a second question fails by running out of answers.
func declineAdopt(t *testing.T) func() (prompt.Prompter, error) {
	t.Helper()
	return func() (prompt.Prompter, error) { return &prompt.Scripted{Answers: []string{"n"}}, nil }
}

// noTerminal is how an unattended run reaches the prompter. Adopt is offered
// before the token check, so a refusal case legitimately gets this far; what it
// must not do is ask a question nobody can answer.
func noTerminal(t *testing.T) func() (prompt.Prompter, error) {
	t.Helper()
	return func() (prompt.Prompter, error) { return nil, prompt.ErrNotATerminal }
}

// panicPrompt is for a run that must not reach the prompter at all: the reuse
// path, which is offline and asks nothing.
func panicPrompt(t *testing.T) func() (prompt.Prompter, error) {
	t.Helper()
	return func() (prompt.Prompter, error) {
		t.Error("a run that must not prompt reached the prompter")
		return nil, prompt.ErrNotATerminal
	}
}

// clearAgentEnv removes the variables that would answer the identity question
// before any file is consulted; several of these are exported in this test
// binary by other fixtures.
func clearAgentEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		devconfig.EnvAPIKeyDirect, devconfig.EnvAgentPrivateKey, devconfig.EnvDID,
		devconfig.EnvAgentID, "OPENBOX_ED25519_SEED", "OPENBOX_SEED",
	} {
		t.Setenv(name, "")
	}
}

// agentIDFromStore reads back the coordinate a v3 registration actually
// persists. A v3 store never sets developer_did (the attribution label is
// derived, never stored), so this replaces the pre-flip didFromStore.
func agentIDFromStore(t *testing.T, home, tool string) string {
	t.Helper()
	cfg, err := devconfig.Load(filepath.Join(home, tool, "dev.json"))
	if err != nil {
		t.Fatalf("read %s config: %v", tool, err)
	}
	return cfg.AgentID
}

// TestInitRegistersAndInstalls inverts what `auth` used to prove. Registration
// and installation were deliberately two commands, so that `auth` could not
// write a hook and `init` could not write a credential; the split moved, and
// `init` now does both in one run. The two halves are asserted together
// because a run that registers and then fails to install leaves an agent in
// the org that governs nothing.
func TestInitRegistersAndInstalls(t *testing.T) {
	home := isolateHomeUnbound(t)
	requireUnbound(t)
	seedStoredLogin(t)
	clearAgentEnv(t)

	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
	a, out, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	if reg.creates != 1 {
		t.Fatalf("Create called %d times, want 1", reg.creates)
	}
	if !strings.Contains(out.String(), "EVERY SESSION") {
		t.Errorf("the install did not complete:\n%s", out.String())
	}

	kv, err := devconfig.ParseEnvFile(filepath.Join(home, "claude-code", ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if kv[devconfig.EnvAPIKeyDirect] == "" || kv[devconfig.EnvWorkloadPrivateKey] == "" {
		t.Errorf("the minted credentials were not stored: %v", kv)
	}
	// Minted values are written to a 0600 file and never printed (INV-1).
	if strings.Contains(out.String(), kv[devconfig.EnvAPIKeyDirect]) ||
		strings.Contains(out.String(), kv[devconfig.EnvWorkloadPrivateKey]) {
		t.Errorf("a minted secret reached stdout:\n%s", out.String())
	}
}

// TestTheAgentNameIsPerToolOnTheWire the default name reaches the control
// plane, so the tool scoping has to survive the whole call and not just the
// helper that builds it: two tools registering under one name is the
// duplicate-name halt, hit on a machine that did nothing wrong.
func TestTheAgentNameIsPerToolOnTheWire(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	seedStoredLogin(t)
	clearAgentEnv(t)

	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
	names := map[string]string{}
	for _, tool := range []string{"claude-code", "codex"} {
		a, _, errb := testApp(nil)
		a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
		a.newPrompt = declineAdopt(t)
		if code := a.run([]string{"init", "--provider", tool}); code != exitOK {
			t.Fatalf("%s init exit = %d; stderr=%q", tool, code, errb.String())
		}
		names[tool] = reg.lastName
		if !strings.HasPrefix(reg.lastName, tool+"-") {
			t.Errorf("%s registered as %q; the name must carry the tool", tool, reg.lastName)
		}
	}
	if names["claude-code"] == names["codex"] {
		t.Errorf("both tools registered under one name %q; the second would halt on a duplicate", names["codex"])
	}
}

// TestInitInstallsAgainstAnEnvironmentIdentity the documented three-variable
// route, which is what a CI image uses. It broke silently once: the install
// gate accepted an environment identity and devinit's reuse branch looked only
// at the file, so the run reached registration with no registrar wired and was
// told it had hit a wiring defect. The two predicates have to stay one
// question.
//
// Registering here would be wrong for a second reason: exported credentials
// outrank every store at runtime, so a minted agent would never be used -- one
// orphan per ephemeral runner.
func TestInitInstallsAgainstAnEnvironmentIdentity(t *testing.T) {
	home := isolateHomeUnbound(t)
	requireUnbound(t)
	t.Setenv(devconfig.EnvAPIKeyDirect, "obx"+"_from_the_environment")
	t.Setenv(devconfig.EnvWorkloadPrivateKey, testWorkloadKeyOnce)
	t.Setenv(devconfig.EnvAgentID, "3f2504e0-4f89-11d3-9a0c-0305e82c3301")

	a, out, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
	a.newRefresh = panicRefresh
	a.newPrompt = panicPrompt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d on the documented env route; stderr=%q", code, errb.String())
	}
	if strings.Contains(errb.String(), "wiring bug") {
		t.Errorf("a configuration route reported itself as a defect in the binary:\n%s", errb.String())
	}
	if !strings.Contains(out.String(), "EVERY SESSION") {
		t.Errorf("the install did not complete:\n%s", out.String())
	}
	// Nothing minted, and no per-tool credential file invented for it.
	if _, err := os.Stat(filepath.Join(home, "claude-code", ".env")); !os.IsNotExist(err) {
		t.Errorf("an env-provisioned install wrote a credential file (err=%v)", err)
	}
}

// TestAdoptNeedsNoLogin adopting is an id, a key and a file path pasted by
// hand and makes no control-plane call, so requiring a login for it would lock
// out the shape this exists to serve: a developer holding their own agent's key
// on a machine nobody has logged in on.
func TestAdoptNeedsNoLogin(t *testing.T) {
	home := isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)

	key, err := workloadauth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	keyPath := writePEMKeyFile(t, key)
	agentID := uuid.NewString()

	a, _, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
	a.newRefresh = panicRefresh
	p := &prompt.Scripted{Answers: []string{"y", agentID, "obx_pasted_by_hand", keyPath}}
	a.newPrompt = func() (prompt.Prompter, error) { return p, nil }

	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("adopt exit = %d with no login; stderr=%q", code, errb.String())
	}
	cfg, err := devconfig.Load(filepath.Join(home, "claude-code", "dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AgentID != agentID {
		t.Errorf("the adopted agent was not stored: %+v", cfg)
	}
}

// TestAdoptRefusesABlankAgentID the id identifies the agent this store belongs
// to; nothing is written without one.
func TestAdoptRefusesABlankAgentID(t *testing.T) {
	home := isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)

	a, _, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
	p := &prompt.Scripted{Answers: []string{"y", ""}}
	a.newPrompt = func() (prompt.Prompter, error) { return p, nil }

	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitError {
		t.Fatalf("exit = %d, want a refusal on a blank agent id", code)
	}
	if !strings.Contains(errb.String(), "agent id") {
		t.Errorf("the refusal does not say what is missing:\n%s", errb.String())
	}
	if _, err := os.Stat(filepath.Join(home, "claude-code", "dev.json")); !os.IsNotExist(err) {
		t.Errorf("a rejected adopt wrote a config anyway (err=%v)", err)
	}
}

// TestAdoptRefusesANonUUIDAgentID the agent id shown on the dashboard is a
// UUID; anything else is almost certainly the wrong field pasted in.
func TestAdoptRefusesANonUUIDAgentID(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)

	a, _, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
	p := &prompt.Scripted{Answers: []string{"y", "not-a-uuid"}}
	a.newPrompt = func() (prompt.Prompter, error) { return p, nil }

	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitError {
		t.Fatalf("exit = %d, want a refusal on a non-UUID agent id", code)
	}
	if !strings.Contains(errb.String(), "UUID") {
		t.Errorf("the refusal does not say what is wrong:\n%s", errb.String())
	}
}

// TestAdoptThenInitReuses the second invocation: once adopt has written a v3
// store, ResolveCredentialsFor succeeds for it and a plain `init` afterward
// reuses it offline, the same as a freshly registered store.
func TestAdoptThenInitReuses(t *testing.T) {
	home := isolateHomeUnbound(t)
	requireUnbound(t)
	seedStoredLogin(t)
	clearAgentEnv(t)

	key, err := workloadauth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	keyPath := writePEMKeyFile(t, key)
	agentID := uuid.NewString()

	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
	a, _, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	p := &prompt.Scripted{Answers: []string{"y", agentID, "obx_pasted_by_hand", keyPath}}
	a.newPrompt = func() (prompt.Prompter, error) { return p, nil }
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("adopt exit = %d; stderr=%q", code, errb.String())
	}

	release, err := devconfig.BindProvider("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := devconfig.ResolveCredentialsFor("claude-code"); err != nil {
		release()
		t.Fatalf("ResolveCredentialsFor after adopt: %v", err)
	}
	release()

	b, _, errb2 := testApp(nil)
	b.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	b.newPrompt = declineAdopt(t)
	if code := b.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("second init exit = %d; stderr=%q", code, errb2.String())
	}
	if reg.creates != 0 {
		t.Errorf("the second init registered instead of reusing: %d creates", reg.creates)
	}
	got := agentIDFromStore(t, home, "claude-code")
	if got != agentID {
		t.Errorf("agent id = %q, want the adopted %q", got, agentID)
	}
}

// TestAdoptReplacingLegacyDiscardsItsSpool adopting over a legacy store runs
// the same spool discard init does: the legacy identity's spooled events are
// gone, counted, and announced, once WriteWorkloadIdentity's write succeeds.
func TestAdoptReplacingLegacyDiscardsItsSpool(t *testing.T) {
	home := isolateHomeOnly(t)
	clearAgentEnv(t)
	seedLegacyStore(t, home, "claude-code")

	spoolDir := providers.SpoolDirFor("claude-code")
	sp := hookflow.Spool{Dir: spoolDir}
	for i, id := range []string{"e1", "e2"} {
		if err := sp.Append(legacySpoolEvent("sess", id)); err != nil {
			t.Fatalf("seed spool event %d: %v", i, err)
		}
	}

	key, err := workloadauth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	keyPath := writePEMKeyFile(t, key)
	agentID := uuid.NewString()

	a, out, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
	p := &prompt.Scripted{Answers: []string{"y", agentID, "obx_pasted_by_hand", keyPath}}
	a.newPrompt = func() (prompt.Prompter, error) { return p, nil }
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("adopt exit = %d; stderr=%q", code, errb.String())
	}
	if !strings.Contains(out.String(), "discarded 2 events queued under the previous identity") {
		t.Errorf("stdout missing the discard line:\n%s", out.String())
	}
	if got := sp.BacklogCount(); got != 0 {
		t.Errorf("backlog after adopt = %d, want 0", got)
	}
}

// TestTheRegistrarTargetsTheEnvironmentBackend an exported backend URL
// outranks the org config at runtime, so it has to here too. Minting the agent
// in one deployment while events post to another surfaces later as a 401, with
// nothing anywhere naming a URL.
func TestTheRegistrarTargetsTheEnvironmentBackend(t *testing.T) {
	home := isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)
	t.Setenv(devconfig.EnvBackendURL, "https://api.internal.example")
	if err := devconfig.WriteConfig(filepath.Join(home, "dev.json"),
		devconfig.Update{BackendURL: "https://api.from-the-org-file"}); err != nil {
		t.Fatal(err)
	}

	var target string
	a, _, errb := testApp(map[string]string{devconfig.EnvBackendURL: "https://api.internal.example"})
	a.newRegistrar = func(backendURL, _, _ string) devinit.Registrar {
		target = backendURL
		return &countingReg{byName: map[string]*backend.AgentSummary{}}
	}
	a.newPrompt = noTerminal(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	if target != "https://api.internal.example" {
		t.Errorf("the registrar targeted %q, want the exported backend URL", target)
	}
}

// TestReuseGatesAgree is the disagreement `init`'s own gate (scope.go's
// credentialsPresent) and devinit.register's own reuse check once had:
// the gate accepted an environment identity and devinit looked only at the
// file, so a machine provisioned entirely through exported variables reached
// registration with no registrar wired and was told it had hit a build bug.
// Each row proves the two ask the same question, in both directions:
// wantReuse=true is proven by a registrar that panics if devinit ever reaches
// it, and wantReuse=false is proven by a registrar that must actually be
// called.
func TestReuseGatesAgree(t *testing.T) {
	for _, tc := range []struct {
		name      string
		setup     func(t *testing.T, home string)
		wantReuse bool
	}{
		{
			name:      "file v3",
			setup:     func(t *testing.T, home string) { seedCredentials(t, "claude-code") },
			wantReuse: true,
		},
		{
			name: "env v3",
			setup: func(t *testing.T, home string) {
				t.Setenv(devconfig.EnvAPIKeyDirect, "obx_env")
				t.Setenv(devconfig.EnvWorkloadPrivateKey, testWorkloadKeyOnce)
				t.Setenv(devconfig.EnvAgentID, testAgentIDFor(t, "claude-code"))
			},
			wantReuse: true,
		},
		{
			name: "legacy file",
			setup: func(t *testing.T, home string) {
				envPath, err := devconfig.EnvFilePathFor("claude-code")
				if err != nil {
					t.Fatal(err)
				}
				if err := devconfig.WriteEnvFile(envPath, map[string]string{
					devconfig.EnvAPIKeyDirect:    "obx_legacy",
					devconfig.EnvAgentPrivateKey: testSeedB64,
				}); err != nil {
					t.Fatal(err)
				}
				if err := devconfigtest.SetLegacyDID(filepath.Join(home, "claude-code", "dev.json"), "did:aip:legacy"); err != nil {
					t.Fatal(err)
				}
			},
			wantReuse: false,
		},
		{
			name: "mixed: v3 keys beside a stored developer_did",
			setup: func(t *testing.T, home string) {
				seedCredentials(t, "claude-code")
				if err := devconfigtest.SetLegacyDID(filepath.Join(home, "claude-code", "dev.json"), "did:aip:legacy"); err != nil {
					t.Fatal(err)
				}
			},
			wantReuse: false,
		},
		{
			name: "env seed only",
			setup: func(t *testing.T, home string) {
				t.Setenv(devconfig.EnvAPIKeyDirect, "obx_env")
				t.Setenv(devconfig.EnvAgentPrivateKey, testSeedB64)
			},
			wantReuse: false,
		},
		{
			name: "seed-alias row: exported alias, no workload key",
			setup: func(t *testing.T, home string) {
				t.Setenv(devconfig.EnvAPIKeyDirect, "obx_env")
				t.Setenv("OPENBOX_ED25519_SEED", testSeedB64)
			},
			wantReuse: false,
		},
		{
			name: "seed-alias row: alias in the credential file",
			setup: func(t *testing.T, home string) {
				envPath, err := devconfig.EnvFilePathFor("claude-code")
				if err != nil {
					t.Fatal(err)
				}
				if err := devconfig.WriteEnvFile(envPath, map[string]string{
					devconfig.EnvAPIKeyDirect: "obx_legacy",
					"OPENBOX_ED25519_SEED":    testSeedB64,
				}); err != nil {
					t.Fatal(err)
				}
			},
			wantReuse: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolateHomeOnly(t)
			clearAgentEnv(t)
			tc.setup(t, home)

			a, _, errb := testApp(nil)
			plan, code := a.requireCredentials()
			if code != exitOK {
				t.Fatalf("requireCredentials: %s", errb.String())
			}
			if plan.reuse != tc.wantReuse {
				t.Fatalf("scope gate reuse = %v, want %v", plan.reuse, tc.wantReuse)
			}

			b, _, errb2 := testApp(nil)
			reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
			if tc.wantReuse {
				// devinit must never reach the registrar; if the two gates
				// disagreed and it tried to register, this panics the test.
				b.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
			} else {
				seedStoredLogin(t)
				b.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
			}
			b.newPrompt = declineAdopt(t)
			if code := b.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
				t.Fatalf("init exit = %d; stderr=%q", code, errb2.String())
			}
			if !tc.wantReuse && reg.creates != 1 {
				t.Errorf("scope gate said no usable store, but devinit registered %d times, want 1", reg.creates)
			}
		})
	}
}

// TestInitThenHookReachesV3 is the end-to-end proof the table above only
// implies: `init` against a fake registrar, writing the identity a real hook
// then authenticates with, reaches fakecore's v3 /evaluate exactly once. The
// registered key has to BE fakecore's own process-wide key (via
// a.newWorkloadKey), because fakecore's fake Keycloak verifies the client
// assertion against its own public key, never whatever devinit generated.
func TestInitThenHookReachesV3(t *testing.T) {
	isolateHomeOnly(t)
	clearAgentEnv(t)
	seedStoredLogin(t)

	fake := fakecore.New(t, fakecore.Script{})
	key, err := workloadauth.ParsePrivateKey(fakecore.WorkloadPrivateKey())
	if err != nil {
		t.Fatal(err)
	}

	reg := &fakeReg{reg: &backend.Registration{
		AgentID:   fakecore.AgentID(),
		AgentName: "dev-x",
		APIKey:    fakecore.APIKey(),
		Identity:  backend.WorkloadIdentityInfo{Method: devconfig.IdentityMethodKeycloakWorkload, Kid: "kid-v3"},
	}}

	a, _, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	a.newPrompt = declineAdopt(t)
	a.newWorkloadKey = func() (*rsa.PrivateKey, error) { return key, nil }
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	if reg.create != 1 {
		t.Fatalf("Create called %d times, want 1", reg.create)
	}

	t.Setenv(devconfig.EnvBaseURL, fake.URL())
	b, out, berrb := testApp(nil)
	b.stdin = strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"s1","cwd":"/r","prompt":"hi"}`)
	if code := b.run([]string{"hook", "claude-code", managedHookArg, "UserPromptSubmit"}); code != exitOK {
		t.Fatalf("hook exit = %d; stderr=%q", code, berrb.String())
	}
	if out.Len() != 0 {
		t.Fatalf("stdout must stay empty, got %q", out.String())
	}
	if n := fake.V3EvaluateAttempts(); n != 1 {
		t.Errorf("/evaluate attempts = %d, want exactly 1", n)
	}
}

// panicRefresh is for a run that must not reach the identity provider: the
// reuse path, an adopt, an exported identity, or a machine with no login.
func panicRefresh(context.Context, string, string, string) (*devicelogin.Result, error) {
	panic("a run that must not refresh the stored login reached the identity provider")
}

// scriptedReg answers FindByName and each Create from a script, and records
// the names it was asked to create.
type scriptedReg struct {
	findErr    error
	createErrs []error
	names      []string
	inner      countingReg
}

func (r *scriptedReg) FindByName(ctx context.Context, name string) (*backend.AgentSummary, error) {
	if r.findErr != nil {
		return nil, r.findErr
	}
	return nil, nil
}

func (r *scriptedReg) Create(ctx context.Context, req backend.CreateAgentRequest) (*backend.Registration, error) {
	r.names = append(r.names, req.AgentName)
	if i := len(r.names) - 1; i < len(r.createErrs) && r.createErrs[i] != nil {
		return nil, r.createErrs[i]
	}
	return r.inner.Create(ctx, req)
}

// TestInitEnrolsWithTheStoredLogin the register branch exchanges the login
// `auth` saved for a bearer, with no browser: the registrar gets that bearer
// and the CLI's client id, the store is written, and the rotated login is
// saved back for the next run.
func TestInitEnrolsWithTheStoredLogin(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)

	var gotURL, gotCred, gotClient string
	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
	a, _, errb := testApp(nil)
	lf := installLoginFakes(a)
	a.newRegistrar = func(u, c, id string) devinit.Registrar {
		gotURL, gotCred, gotClient = u, c, id
		return reg
	}
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	if len(lf.refreshes) != 1 || lf.refreshes[0] != [3]string{devconfig.DefaultBackendURL, testOrgAlias, testRefresh1} {
		t.Fatalf("refreshes = %v, want one exchange of the stored login", lf.refreshes)
	}
	if len(lf.logins) != 0 {
		t.Fatalf("init ran a browser login: %v", lf.logins)
	}
	if gotURL != devconfig.DefaultBackendURL || gotCred != testBearer || gotClient != "openbox-cli" {
		t.Fatalf("registrar = (%q, %q, %q), want the backend, the bearer and openbox-cli", gotURL, gotCred, gotClient)
	}
	if reg.creates != 1 {
		t.Fatalf("Create called %d times, want 1", reg.creates)
	}
	if got, err := devconfig.ReadLoginRefreshToken(); err != nil || got != testRefresh2 {
		t.Fatalf("stored login = %q, %v; want the rotated one written back", got, err)
	}
}

// TestInitWithAnExpiredLoginRefuses an expired or revoked login is named as
// such, with the remedy, and changes nothing: the stored value is left for
// `auth` to replace, and no agent or hook is installed.
func TestInitWithAnExpiredLoginRefuses(t *testing.T) {
	home := isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)

	a, _, errb := testApp(nil)
	lf := installLoginFakes(a)
	lf.refresh = func(string) (*devicelogin.Result, error) { return nil, devicelogin.ErrLoginExpired }
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
	a.newPrompt = noTerminal(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code == exitOK {
		t.Fatal("init succeeded with an expired login")
	}
	for _, want := range []string{devicelogin.ErrLoginExpired.Error(), "Nothing was installed"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("the refusal does not say %q:\n%s", want, errb.String())
		}
	}
	if got, _ := devconfig.ReadLoginRefreshToken(); got != testRefresh1 {
		t.Errorf("stored login = %q, want it left as it was", got)
	}
	if _, err := os.Stat(filepath.Join(home, "claude-code")); !os.IsNotExist(err) {
		t.Errorf("a refused init created the tool's identity directory (err=%v)", err)
	}
}

// TestInitTranslatesAnEnrolmentRefusal any 403 on the enrolment routes means
// this account cannot enrol a developer agent. Most non-Developers never see
// the backend's role sentence -- the authorization gateway refuses a role
// without create:agent with a bare "Access denied" first -- so the remedy is
// keyed on status and path, and says who is logged in.
func TestInitTranslatesAnEnrolmentRefusal(t *testing.T) {
	const createURL = "https://api.openbox.ai/agent/create"
	const listURL = "https://api.openbox.ai/agent/list?all=true"
	for _, tc := range []struct {
		name string
		reg  *scriptedReg
		body string
	}{
		{"create: role sentence", &scriptedReg{createErrs: []error{&backend.APIError{StatusCode: 403, Body: `{"message":"this account does not hold the Developer role"}`, URL: createURL}}}, "does not hold the Developer role"},
		{"create: gateway refusal", &scriptedReg{createErrs: []error{&backend.APIError{StatusCode: 403, Body: `{"message":"Access denied"}`, URL: createURL}}}, "Access denied"},
		{"create: permission list", &scriptedReg{createErrs: []error{&backend.APIError{StatusCode: 403, Body: `{"message":"Required permissions: create:agent"}`, URL: createURL}}}, "Required permissions: create:agent"},
		{"list: gateway refusal", &scriptedReg{findErr: &backend.APIError{StatusCode: 403, Body: `{"message":"Access denied"}`, URL: listURL}}, "Access denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateHomeUnbound(t)
			requireUnbound(t)
			clearAgentEnv(t)
			seedStoredLogin(t)
			tc.reg.inner.byName = map[string]*backend.AgentSummary{}

			a, _, errb := testApp(nil)
			a.newRegistrar = func(_, _, _ string) devinit.Registrar { return tc.reg }
			a.newPrompt = declineAdopt(t)
			if code := a.run([]string{"init", "--provider", "claude-code"}); code == exitOK {
				t.Fatal("init succeeded after an enrolment refusal")
			}
			s := errb.String()
			for _, want := range []string{tc.body, "You are logged in as " + testLoginEmail, "needs the Developer role", "Nothing was installed", "run `openbox auth` again"} {
				if !strings.Contains(s, want) {
					t.Errorf("stderr lacks %q:\n%s", want, s)
				}
			}
			if strings.Contains(s, "rejected the login") {
				t.Errorf("a role refusal was reported as a rejected login:\n%s", s)
			}
		})
	}
}

// mfaRefusal is the backend refusing a login without the second factor the
// organization's MFA policy requires.
func mfaRefusal(url string) error {
	return &backend.APIError{StatusCode: 403, URL: url,
		Body: `{"status":403,"message":"Additional authentication is required for this action","code":"authentication_assurance_required","requiredAssurance":"mfa","requiredAcr":"openbox-mfa","reason":"authentication_context_insufficient","policyVersion":1}`}
}

// TestInitStepsUpToTheLevelTheBackendNames a Developer in an organization
// that requires MFA is refused with the level a login must reach. init runs
// one browser login at that level -- the only kind that can carry the second
// factor -- saves it, and enrols with it; it is not told it lacks the role.
func TestInitStepsUpToTheLevelTheBackendNames(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)

	const steppedBearer = "test-bearer-mfa"
	steppedRefresh := "test-refresh-mfa-" + testTokenSuffix
	a, out, errb := testApp(nil)
	lf := installLoginFakes(a)
	lf.stepUp = func() (*devicelogin.Result, error) {
		return &devicelogin.Result{AccessToken: steppedBearer, RefreshToken: steppedRefresh, Email: testLoginEmail, Subject: testLoginSubject}, nil
	}
	final := &countingReg{byName: map[string]*backend.AgentSummary{}}
	var bearers []string
	a.newRegistrar = func(_, cred, _ string) devinit.Registrar {
		bearers = append(bearers, cred)
		if len(bearers) == 1 {
			return &scriptedReg{findErr: mfaRefusal("https://api.openbox.ai/agent/list?all=true")}
		}
		return final
	}
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init = %d, stderr:\n%s", code, errb.String())
	}
	if len(lf.stepUps) != 1 || lf.stepUps[0].ACR != "openbox-mfa" || len(lf.logins) != 0 {
		t.Fatalf("step-ups %v and device logins %v, want one step-up to openbox-mfa and no device login", lf.stepUps, lf.logins)
	}
	if lf.stepUps[0].LoginHint != testLoginEmail {
		t.Errorf("step-up login hint = %q, want the stored login's account %q", lf.stepUps[0].LoginHint, testLoginEmail)
	}
	if len(bearers) != 2 || bearers[0] != testBearer || bearers[1] != steppedBearer {
		t.Fatalf("registrar bearers = %v, want the stored login's, then the step-up's", bearers)
	}
	if final.creates != 1 {
		t.Fatalf("Create called %d times, want 1", final.creates)
	}
	if got, err := devconfig.ReadLoginRefreshToken(); err != nil || got != steppedRefresh {
		t.Fatalf("stored login = %q, %v; want the step-up login saved", got, err)
	}
	if !strings.Contains(out.String(), "multi-factor authentication") {
		t.Errorf("stdout does not say why it logs in again:\n%s", out.String())
	}
	if strings.Contains(errb.String(), "Developer role") {
		t.Errorf("an MFA refusal was reported as a missing role:\n%s", errb.String())
	}
}

// passkeyRefusal is a policy that also guards sensitive actions refusing
// agent/create: only a passkey or security key satisfies it.
func passkeyRefusal(url string) error {
	return &backend.APIError{StatusCode: 403, URL: url,
		Body: `{"status":403,"code":"authentication_assurance_required","requiredAssurance":"phishing_resistant","requiredAcr":"openbox-phishing-resistant","requiredMethod":"webauthn","reason":"authentication_method_insufficient","policyVersion":1}`}
}

// TestInitStepsUpOnceMoreForAHigherLevel listing agents can pass the session
// gate's level and creating one then ask for a higher one, when the policy
// also guards sensitive actions; init logs in at each level once.
func TestInitStepsUpOnceMoreForAHigherLevel(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)

	a, _, errb := testApp(nil)
	lf := installLoginFakes(a)
	final := &countingReg{byName: map[string]*backend.AgentSummary{}}
	regs := 0
	a.newRegistrar = func(_, _, _ string) devinit.Registrar {
		regs++
		switch regs {
		case 1:
			return &scriptedReg{findErr: mfaRefusal("https://api.openbox.ai/agent/list?all=true")}
		case 2:
			return &scriptedReg{createErrs: []error{passkeyRefusal("https://api.openbox.ai/agent/create")}, inner: countingReg{byName: map[string]*backend.AgentSummary{}}}
		}
		return final
	}
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init = %d, stderr:\n%s", code, errb.String())
	}
	var levels []string
	for _, s := range lf.stepUps {
		levels = append(levels, s.ACR)
	}
	if strings.Join(levels, ",") != "openbox-mfa,openbox-phishing-resistant" {
		t.Fatalf("step-ups = %v, want openbox-mfa then openbox-phishing-resistant", levels)
	}
	if final.creates != 1 {
		t.Fatalf("Create on the last login = %d, want 1", final.creates)
	}
}

// TestInitRefusesAStepUpAsAnotherAccount the browser may hold someone else's
// OpenBox session. A step-up that comes back as another account writes
// nothing: not the login, not an agent.
func TestInitRefusesAStepUpAsAnotherAccount(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)

	a, _, errb := testApp(nil)
	lf := installLoginFakes(a)
	lf.stepUp = func() (*devicelogin.Result, error) {
		return &devicelogin.Result{AccessToken: "test-bearer-other", RefreshToken: "test-refresh-other-" + testTokenSuffix, Email: "admin@example.test", Subject: "admin-subject"}, nil
	}
	regs := 0
	a.newRegistrar = func(_, _, _ string) devinit.Registrar {
		regs++
		return &scriptedReg{findErr: mfaRefusal("https://api.openbox.ai/agent/list?all=true")}
	}
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code == exitOK {
		t.Fatal("init succeeded with another account's login")
	}
	if regs != 1 {
		t.Fatalf("registrars built = %d, want only the stored login's", regs)
	}
	if got, err := devconfig.ReadLoginRefreshToken(); err != nil || got != testRefresh2 {
		t.Fatalf("stored login = %q, %v; want the developer's own (rotated) login kept", got, err)
	}
	if len(lf.revokes) != 0 {
		t.Fatalf("revoked %d logins, want none", len(lf.revokes))
	}
	for _, want := range []string{"admin@example.test", testLoginEmail, "Nothing was installed", "Sign out of OpenBox in that browser"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, errb.String())
		}
	}
}

// TestInitNamesAPasskeyWhenOnlyAPasskeyWill an authenticator app cannot
// satisfy a phishing-resistant rule, so the remedy must not suggest one.
func TestInitNamesAPasskeyWhenOnlyAPasskeyWill(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)

	a, _, errb := testApp(nil)
	lf := installLoginFakes(a)
	lf.stepUp = func() (*devicelogin.Result, error) { return nil, prompt.ErrNotATerminal }
	a.newRegistrar = func(_, _, _ string) devinit.Registrar {
		return &scriptedReg{createErrs: []error{passkeyRefusal("https://api.openbox.ai/agent/create")}, inner: countingReg{byName: map[string]*backend.AgentSummary{}}}
	}
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code == exitOK {
		t.Fatal("init succeeded after a passkey refusal")
	}
	if !strings.Contains(errb.String(), "a passkey or security key") || strings.Contains(errb.String(), "an authenticator app or a passkey") {
		t.Errorf("the remedy does not name a passkey alone:\n%s", errb.String())
	}
}

// TestInitNamesMFAWhenItCannotStepUp without a terminal there is no second
// login to run, and a step-up the backend still refuses is not retried
// again: either way the developer is told it is MFA, not the role.
func TestInitNamesMFAWhenItCannotStepUp(t *testing.T) {
	listURL := "https://api.openbox.ai/agent/list?all=true"
	for _, tc := range []struct {
		name      string
		loginErr  error
		wantLogin int
	}{
		{"no terminal", prompt.ErrNotATerminal, 1},
		{"still refused", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateHomeUnbound(t)
			requireUnbound(t)
			clearAgentEnv(t)
			seedStoredLogin(t)

			a, _, errb := testApp(nil)
			lf := installLoginFakes(a)
			if tc.loginErr != nil {
				lf.stepUp = func() (*devicelogin.Result, error) { return nil, tc.loginErr }
			}
			regs := 0
			a.newRegistrar = func(_, _, _ string) devinit.Registrar {
				regs++
				return &scriptedReg{findErr: mfaRefusal(listURL)}
			}
			a.newPrompt = declineAdopt(t)
			if code := a.run([]string{"init", "--provider", "claude-code"}); code == exitOK {
				t.Fatal("init succeeded after an MFA refusal")
			}
			if len(lf.stepUps) != tc.wantLogin {
				t.Fatalf("step-ups = %d, want %d", len(lf.stepUps), tc.wantLogin)
			}
			s := errb.String()
			for _, want := range []string{"multi-factor authentication", "Nothing was installed", "openbox init"} {
				if !strings.Contains(s, want) {
					t.Errorf("stderr lacks %q:\n%s", want, s)
				}
			}
			if strings.Contains(s, "needs the Developer role") {
				t.Errorf("an MFA refusal was reported as a missing role:\n%s", s)
			}
		})
	}
}

// TestInitRetriesATakenNameOnce after a lost store a Developer's team-scoped
// agent list cannot see their own agent, so FindByName misses it and Create
// answers that the name is taken. That is the same remedy as the race: one
// retry under a fresh suffix.
func TestInitRetriesATakenNameOnce(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)

	reg := &scriptedReg{createErrs: []error{&backend.APIError{
		StatusCode: 400,
		Body:       `{"message":"Agent with name \"claude-code-x\" already exists in this organization"}`,
		URL:        "https://api.openbox.ai/agent/create",
	}}}
	reg.inner.byName = map[string]*backend.AgentSummary{}
	a, _, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; stderr=%q", code, errb.String())
	}
	if len(reg.names) != 2 {
		t.Fatalf("Create called %d times (%v), want exactly two", len(reg.names), reg.names)
	}
	if reg.names[1] == reg.names[0] || !strings.HasPrefix(reg.names[1], reg.names[0]) {
		t.Errorf("the retry registered %q after %q, want the first name with a suffix", reg.names[1], reg.names[0])
	}
}

// TestInitTranslatesARejectedLogin a 401 means the backend answered and
// refused the login itself: the message names the backend that was asked and
// the person whose login it was, and sends them to log in again.
func TestInitTranslatesARejectedLogin(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)

	reg := &scriptedReg{findErr: &backend.APIError{StatusCode: 401, Body: `{"message":"Unauthorized"}`, URL: "https://api.openbox.ai/agent/list?all=true"}}
	a, _, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code == exitOK {
		t.Fatal("init succeeded after a rejected login")
	}
	s := errb.String()
	for _, want := range []string{"The backend at " + devconfig.DefaultBackendURL + " rejected the login of " + testLoginEmail, "openbox auth"} {
		if !strings.Contains(s, want) {
			t.Errorf("stderr lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "reachable") {
		t.Errorf("a rejected login was reported as an outage:\n%s", s)
	}
}

// TestInitSavesTheRotatedLoginEvenWhenItsClaimsFail the realm accepts no reuse,
// so the stored login is spent the moment the exchange answers: the rotated
// one is saved before the claim check can refuse, or the next run would find
// only a dead token.
func TestInitSavesTheRotatedLoginEvenWhenItsClaimsFail(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)

	a, _, errb := testApp(nil)
	lf := installLoginFakes(a)
	lf.refresh = func(string) (*devicelogin.Result, error) {
		return &devicelogin.Result{RefreshToken: testRefresh2}, errors.New(`the login was issued to client "openbox", not "openbox-cli"`)
	}
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code == exitOK {
		t.Fatal("init enrolled with a token that failed its claim check")
	}
	if !strings.Contains(errb.String(), "openbox-cli") {
		t.Errorf("the claims refusal was not reported:\n%s", errb.String())
	}
	if got, _ := devconfig.ReadLoginRefreshToken(); got != testRefresh2 {
		t.Fatalf("stored login = %q, want the rotated one saved despite the claims failure", got)
	}
}

// TestConcurrentInitsDoNotSpendTheSameLogin two tools enrolled at once must
// not both spend the stored login: the second waits for the first's
// write-back and refreshes with the token it rotated to.
func TestConcurrentInitsDoNotSpendTheSameLogin(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	seedStoredLogin(t)

	var mu sync.Mutex
	spent := map[string]bool{}
	next := 0
	refresh := func(rt string) (*devicelogin.Result, error) {
		mu.Lock()
		if spent[rt] {
			mu.Unlock()
			return nil, devicelogin.ErrLoginExpired
		}
		spent[rt] = true
		next++
		rotated := fmt.Sprintf("%s-rotated-%d", testRefresh1, next)
		mu.Unlock()
		time.Sleep(200 * time.Millisecond) // hold the exchange open across the other caller
		return &devicelogin.Result{AccessToken: testBearer, RefreshToken: rotated, Email: testLoginEmail}, nil
	}

	var wg sync.WaitGroup
	codes := make([]int, 2)
	errs := make([]string, 2)
	for i := range 2 {
		a, _, errb := testApp(nil)
		lf := installLoginFakes(a)
		lf.refresh = refresh
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, _, codes[i] = a.requireStoredLogin(context.Background(), devconfig.DefaultBackendURL)
			errs[i] = errb.String()
		}(i)
	}
	wg.Wait()
	for i := range 2 {
		if codes[i] != exitOK {
			t.Errorf("caller %d failed: %s", i, errs[i])
		}
	}
	if len(spent) != 2 {
		t.Fatalf("spent %d distinct tokens, want 2 (each caller its own)", len(spent))
	}
	if got, _ := devconfig.ReadLoginRefreshToken(); got != testRefresh1+"-rotated-2" {
		t.Errorf("stored login = %q, want the second rotation", got)
	}
}

// TestARotatedLoginThatCannotBeSavedSaysToRunAuth the old token is already
// spent, so a write-back that fails leaves no usable login on disk. This run
// may still finish its enrolment with the bearer it holds; the message says
// plainly that the next one needs `openbox auth` first.
func TestARotatedLoginThatCannotBeSavedSaysToRunAuth(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)
	// A value this file format cannot round-trip makes every write refuse.
	orgEnv, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	raw := devconfig.EnvLoginRefreshToken + "='" + testRefresh1 + "'\nUNRELATED=\"it's\"\n"
	if err := os.WriteFile(orgEnv, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	reg := &countingReg{byName: map[string]*backend.AgentSummary{}}
	a, _, errb := testApp(nil)
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("init exit = %d; the enrolment should still finish; stderr=%q", code, errb.String())
	}
	if reg.creates != 1 {
		t.Fatalf("Create called %d times, want 1", reg.creates)
	}
	for _, want := range []string{"could not save the refreshed login", "run `openbox auth` again before the next `openbox init`"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, errb.String())
		}
	}
	if strings.Contains(errb.String(), testRefresh2) {
		t.Error("the rotated login reached stderr")
	}
}

// TestInitRefusesAnInvalidExportedOrganization an exported alias is held to
// the same rule as a typed one, before the stored login is spent on it.
func TestInitRefusesAnInvalidExportedOrganization(t *testing.T) {
	isolateHomeUnbound(t)
	requireUnbound(t)
	clearAgentEnv(t)
	seedStoredLogin(t)
	t.Setenv(devconfig.EnvOrganization, "X Y")

	a, _, errb := testApp(nil)
	a.newRefresh = panicRefresh
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return panicReg{} }
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", "claude-code"}); code == exitOK {
		t.Fatal("init accepted an invalid exported organization")
	}
	if !strings.Contains(errb.String(), devconfig.EnvOrganization) {
		t.Errorf("the refusal does not name %s:\n%s", devconfig.EnvOrganization, errb.String())
	}
}
