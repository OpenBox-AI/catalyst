package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

const testEngine = "/opt/openbox/bin/openbox"

func testInstaller(t *testing.T) (Installer, string) {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "openbox", "dev.json")
	return Installer{ConfigPath: cfg, EngineBinary: testEngine}, cfg
}

// isolatedCodexHome points CODEX_HOME at an empty directory of the test's own
// and returns it, so an assertion that the install wrote nothing there means
// something.
func isolatedCodexHome(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "codex-home")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", dir)
	return dir
}

// TestInstaller_WritesConfigAndNoUserHooks: the hooks live in the admin-owned
// requirements.toml, which only the elevated step writes, so the
// developer-level install writes the dev config and nothing under ~/.codex.
func TestInstaller_WritesConfigAndNoUserHooks(t *testing.T) {
	codexHome := isolatedCodexHome(t)
	inst, cfgPath := testInstaller(t)
	if inst.Name() != "codex" {
		t.Errorf("Name = %q", inst.Name())
	}
	if !inst.Available() {
		t.Error("adapter must report Available()==true (not a stub)")
	}

	if err := inst.Install(CredentialRef{AgentID: testAgentID}); err != nil {
		t.Fatalf("install: %v", err)
	}

	if _, err := os.Stat(DefaultHooksPath()); !os.IsNotExist(err) {
		t.Errorf("install wrote the user-level hooks.json at %s (stat err %v); hooks belong in the managed file", DefaultHooksPath(), err)
	}
	entries, err := os.ReadDir(codexHome)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("install wrote %d entries under CODEX_HOME, want none", len(entries))
	}
	cfg, err := devconfig.Load(cfgPath)
	if err != nil || cfg.AgentID != testAgentID {
		t.Errorf("dev config wrong: %+v (err %v)", cfg, err)
	}
}

// TestInstaller_LeavesAnExistingUserHooksFileAlone: an older install's
// hooks.json is the migration's to empty, not Install's to rewrite.
func TestInstaller_LeavesAnExistingUserHooksFileAlone(t *testing.T) {
	isolatedCodexHome(t)
	const existing = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/usr/local/bin/notify-done"}]}]}}` + "\n"
	if err := os.WriteFile(DefaultHooksPath(), []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}
	inst, _ := testInstaller(t)
	if err := inst.Install(CredentialRef{AgentID: testAgentID}); err != nil {
		t.Fatalf("install: %v", err)
	}
	if got, _ := os.ReadFile(DefaultHooksPath()); string(got) != existing {
		t.Errorf("install rewrote the user hooks.json:\n%s", got)
	}
}

// TestInstaller_NoSecretInWrittenFiles INV-1: neither the dev config nor the
// managed requirements block may carry a secret; the block carries the
// engine path and event names only, no key, DID or URL.
func TestInstaller_NoSecretInWrittenFiles(t *testing.T) {
	isolatedCodexHome(t)
	inst, cfgPath := testInstaller(t)
	ref := CredentialRef{
		AgentID: testAgentID,
		BaseURL: "https://core.example.ai",
	}
	if err := inst.Install(ref); err != nil {
		t.Fatalf("install: %v", err)
	}
	rawCfg, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(rawCfg), "obx_") {
		t.Errorf("dev config leaked a credential value: %s", rawCfg)
	}

	managed, err := MergeManagedRequirements(nil, testEngine)
	if err != nil {
		t.Fatalf("MergeManagedRequirements: %v", err)
	}
	for _, banned := range []string{"obx_", testDID, "core.example.ai", "api_key", "openbox-dev", testAgentID} {
		if strings.Contains(string(managed), banned) {
			t.Errorf("the managed block must carry engine path + events only; found %q:\n%s", banned, managed)
		}
	}
}

func TestIsOpenBoxHandler_AnchoredShapes(t *testing.T) {
	owned := []string{
		`{"type":"command","command":"\"/opt/x/openbox\" hook codex PreToolUse"}`,
		`{"type":"command","command":"\"/opt/x/openbox\" hook codex --managed PreToolUse"}`, // managed form
		`{"type":"command","command":"openbox hook codex SessionEnd"}`,
		`{"type":"command","command":"\"$CLAUDE_PLUGIN_ROOT/bin/openbox\" hook claude-code PreToolUse"}`, // mangled migration import
		`{"type":"command","command":"  \"/opt/x/openbox\" hook codex PreToolUse  "}`,                    // whitespace-tolerant
	}
	foreign := []string{
		`{"type":"command","command":"audit && \"/opt/x/openbox\" hook codex PreToolUse"}`, // compound
		`{"type":"command","command":"\"/opt/x/openbox\" hook codex PreToolUse; notify"}`,  // trailing command
		`{"type":"command","command":"\"/opt/x/openbox\" hook codex PreToolUse --extra"}`,  // extra args
		`{"type":"command","command":"\"/opt/x/openbox\" hook codex --other PreToolUse"}`,  // unknown flag
		`{"type":"command","command":"sh -c 'openbox hook codex PreToolUse'"}`,             // wrapped
		`{"type":"command","command":"\"unterminated hook codex PreToolUse"}`,              // bad quote
		`{"type":"command","command":"openbox"}`,                                           // bare token
		`{"type":"prompt","command":"openbox hook codex PreToolUse"}`,                      // wrong type
		`{"type":"command","command":"openbox hook cursor PreToolUse"}`,                    // wrong provider
	}
	for _, c := range owned {
		if !isOpenBoxHandler(json.RawMessage(c)) {
			t.Errorf("want OWNED: %s", c)
		}
	}
	for _, c := range foreign {
		if isOpenBoxHandler(json.RawMessage(c)) {
			t.Errorf("want FOREIGN (kept): %s", c)
		}
	}
}

// TestInstaller_PersistsPosture onboarding parity with Claude Code: the posture chosen at
// install time persists into dev.json. Enforce is no longer part of this: it
// has no CLI/install-time knob at all now (ResolveEnforce always reports
// true).
func TestInstaller_PersistsPosture(t *testing.T) {
	isolatedCodexHome(t)
	inst, cfgPath := testInstaller(t)
	tru := true
	ref := CredentialRef{
		AgentID: testAgentID,
		Tier2:   &tru, Findings: &tru,
	}
	if err := inst.Install(ref); err != nil {
		t.Fatalf("install: %v", err)
	}
	cfg, err := devconfig.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Tier2 == nil || !*cfg.Tier2 || cfg.Findings == nil || !*cfg.Findings {
		t.Errorf("posture not persisted: %+v", cfg)
	}
}

// TestInstaller_PreservesPriorSyncCoordinates re-init preserves previously-
// persisted sync coordinates (agent_id / backend_url) when the ref does not
// carry them; the idempotent reuse path.
func TestInstaller_PreservesPriorSyncCoordinates(t *testing.T) {
	isolatedCodexHome(t)
	inst, cfgPath := testInstaller(t)
	if err := inst.Install(CredentialRef{AgentID: "agent-1", BackendURL: "https://backend.example.ai"}); err != nil {
		t.Fatal(err)
	}
	if err := inst.Install(CredentialRef{AgentID: "agent-1"}); err != nil {
		t.Fatal(err)
	}
	cfg, _ := devconfig.Load(cfgPath)
	if cfg.AgentID != "agent-1" || cfg.BackendURL != "https://backend.example.ai" {
		t.Errorf("re-init dropped sync coordinates: %+v", cfg)
	}
}

func TestInstallRequiresAgentID(t *testing.T) {
	inst, cfgPath := testInstaller(t)
	if err := inst.Install(CredentialRef{}); err == nil {
		t.Error("install without an agent id should error")
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Errorf("a refused install still wrote the dev config (stat err %v)", err)
	}
}

// TestManagedCodexCommandShape: the managed command quotes the engine against
// spaces and carries the managed mark between the provider and the event, the
// exact shape ManagedRequirementsInstalled and the ownership parse read back.
func TestManagedCodexCommandShape(t *testing.T) {
	got := managedCodexCommand("/opt/open box/openbox", "PreToolUse")
	if want := `"/opt/open box/openbox" hook codex --managed PreToolUse` + devconfig.CodexGateFallback; got != want {
		t.Errorf("managed command = %q, want %q", got, want)
	}
	if ungated := managedCodexCommand("/opt/openbox", "PostToolUse"); ungated != `"/opt/openbox" hook codex --managed PostToolUse` {
		t.Errorf("an ungated hook changed: %q", ungated)
	}
	if _, rest, ok := managedEngineToken(got); !ok || !ownedInvocation.MatchString(rest) {
		t.Errorf("the managed command is not read back as OpenBox's: rest %q ok %v", rest, ok)
	}
}

// TestInstaller_ReInitKeepsPosture parity with the CC adapter: a re-init that
// says nothing about posture leaves it alone. Enforce has no Update/
// CredentialRef field any more (no install-time knob left at all, since
// ResolveEnforce always reports true).
func TestInstaller_ReInitKeepsPosture(t *testing.T) {
	isolatedCodexHome(t)
	inst, cfgPath := testInstaller(t)
	tru := true

	if err := inst.Install(CredentialRef{
		AgentID: "agent-1", BackendURL: "https://backend.example",
		Tier2: &tru, Findings: &tru,
	}); err != nil {
		t.Fatalf("install: %v", err)
	}
	if err := inst.Install(CredentialRef{
		AgentID: "agent-1",
	}); err != nil {
		t.Fatalf("re-install: %v", err)
	}

	cfg, err := devconfig.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Tier2 == nil || !*cfg.Tier2 || cfg.Findings == nil || !*cfg.Findings {
		t.Errorf("re-init downgraded posture: %+v", cfg)
	}
	if cfg.AgentID != "agent-1" || cfg.BackendURL != "https://backend.example" {
		t.Errorf("re-init dropped the sync coordinates: %+v", cfg)
	}
}

// TestGatedHooks_DriveBothTheGateAndTheInstalledTimeout is the one source of
// truth this adapter uses twice: RunHook's own gate check (hookrun.go) and
// the managed block's raised-ceiling timeout (timeoutFor) must never define
// the gated set independently, or the two can drift -- an install still
// reflecting an old set would kill a gated hook while the gate itself still
// believes it has the raised ceiling's worth of time.
func TestGatedHooks_DriveBothTheGateAndTheInstalledTimeout(t *testing.T) {
	for _, h := range []HookName{HookPreToolUse, HookUserPromptSubmit, HookPermissionRequest} {
		if !h.Gated() {
			t.Errorf("%s must be gated", h)
		}
		if got := timeoutFor(h); got != preToolUseHookTimeoutSec {
			t.Errorf("%s installed timeout = %d, want the gated ceiling %d", h, got, preToolUseHookTimeoutSec)
		}
	}
	for _, h := range []HookName{
		HookSessionStart, HookPostToolUse, HookStop, HookSubagentStart,
		HookSubagentStop, HookPreCompact, HookPostCompact,
	} {
		if h.Gated() {
			t.Errorf("%s must not be gated", h)
		}
	}
	if got := timeoutFor(HookSessionEnd); got != sessionEndHookTimeoutSec {
		t.Errorf("SessionEnd timeout = %d, want %d (never the gated ceiling, even though it is not in the never-gated list above)", got, sessionEndHookTimeoutSec)
	}
}
