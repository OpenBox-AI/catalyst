package main

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
)

// standaloneTestApp is a testApp whose every server seam fails the test: a
// standalone init that reaches a login, a refresh or a registrar has broken
// the one promise the mode makes.
func standaloneTestApp(t *testing.T) (*app, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	a, out, errb := testApp(nil)
	// The developer at their own terminal: init --standalone needs one, and
	// confirms a switch away from a registered cloud install.
	a.newPrompt = developerTerminal("y")
	fail := func(what string) { t.Errorf("standalone init reached %s", what) }
	a.newLogin = func(context.Context, string, string) (*devicelogin.Result, error) {
		fail("the device login")
		return nil, context.Canceled
	}
	a.newRefresh = func(context.Context, string, string, string) (*devicelogin.Result, error) {
		fail("the stored-login refresh")
		return nil, context.Canceled
	}
	a.newStepUpLogin = func(context.Context, string, string, devicelogin.StepUp) (*devicelogin.Result, error) {
		fail("the step-up login")
		return nil, context.Canceled
	}
	a.newRevoke = func(context.Context, string, string) error {
		fail("login revocation")
		return nil
	}
	return a, out, errb
}

func runStandaloneInit(t *testing.T, tool string) (home, out string) {
	t.Helper()
	home = isolateStandaloneHome(t)
	return home, initStandalone(t, tool)
}

// isolateStandaloneHome gives the test an unbound OpenBox home with no agent
// env, no mode override and no managed config. It installs fakeSupervisor, so
// a test that records supervisor calls installs its own harness after it.
func isolateStandaloneHome(t *testing.T) string {
	t.Helper()
	home := isolateHomeUnbound(t)
	clearAgentEnv(t)
	t.Setenv(devconfig.EnvMode, "")
	os.Unsetenv(devconfig.EnvMode)
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "absent.json"))
	return home
}

func initStandalone(t *testing.T, tool string) string {
	t.Helper()
	a, o, e := standaloneTestApp(t)
	if code := a.run([]string{"init", "--provider", tool, "--standalone"}); code != exitOK {
		t.Fatalf("init --standalone exit = %d; stderr=%q", code, e.String())
	}
	return o.String()
}

func TestInitStandaloneWritesALocalInstall(t *testing.T) {
	for _, tool := range []string{"claude-code", "codex"} {
		t.Run(tool, func(t *testing.T) {
			home, out := runStandaloneInit(t, tool)

			cfg, err := devconfig.Load(filepath.Join(home, tool, "dev.json"))
			if err != nil {
				t.Fatalf("read dev.json: %v", err)
			}
			id, err := identity.Ensure(home)
			if err != nil {
				t.Fatalf("read local identity: %v", err)
			}
			if cfg.Mode != devconfig.ModeStandalone {
				t.Errorf("dev.json mode = %q, want standalone", cfg.Mode)
			}
			if cfg.DID != "" {
				t.Errorf("dev.json developer_did = %q, want none: the local DID %q lives only in %s", cfg.DID, id.DeveloperDID, identity.Path(home))
			}
			if !strings.HasPrefix(id.DeveloperDID, identity.DIDPrefix) {
				t.Errorf("local identity DID = %q, want a %s DID", id.DeveloperDID, identity.DIDPrefix)
			}
			if cfg.AgentID != id.AgentID || cfg.AgentID == "" {
				t.Errorf("dev.json agent_id = %q, want the local identity %q", cfg.AgentID, id.AgentID)
			}
			// Telemetry is a local lane in standalone, so it stays on.
			if cfg.Telemetry == nil || !*cfg.Telemetry {
				t.Errorf("dev.json telemetry = %v, want true", cfg.Telemetry)
			}
			if cfg.BackendURL != "" || cfg.BaseURL != "" || cfg.IdentityMethod != "" {
				t.Errorf("dev.json carries server coordinates: backend=%q base=%q identity_method=%q",
					cfg.BackendURL, cfg.BaseURL, cfg.IdentityMethod)
			}

			// No credential of any kind: no workload token cache, and no agent key
			// in any .env under the OpenBox home.
			_ = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if d.Name() == "workload-token.json" {
					t.Errorf("standalone init wrote a workload token: %s", p)
				}
				if d.Name() == ".env" {
					kv, perr := devconfig.ParseEnvFile(p)
					if perr != nil {
						t.Errorf("parse %s: %v", p, perr)
						return nil
					}
					for _, k := range []string{devconfig.EnvAPIKeyDirect, devconfig.EnvWorkloadPrivateKey, devconfig.EnvAgentID} {
						if kv[k] != "" {
							t.Errorf("standalone init wrote %s into %s", k, p)
						}
					}
				}
				return nil
			})

			if !strings.Contains(out, "No OpenBox account is used in standalone mode.") {
				t.Errorf("summary lacks the no-account line:\n%s", out)
			}
			if !strings.Contains(out, "hooks") || !strings.Contains(out, id.AgentID) {
				t.Errorf("summary does not list what was installed:\n%s", out)
			}
			if !strings.Contains(out, "inference provider") {
				t.Errorf("summary does not report the inference providers:\n%s", out)
			}
		})
	}
}

func TestInitStandaloneInstallsTheToolsHooks(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	raw, err := os.ReadFile(devconfig.ManagedHooksFileHere("claude-code").Path)
	if err != nil {
		t.Fatalf("claude-code's managed settings were not written: %v", err)
	}
	if !strings.Contains(string(raw), "hook claude-code --managed PreToolUse") {
		t.Errorf("claude-code's managed settings hold no OpenBox hook:\n%s", raw)
	}
}

func TestInitStandaloneIsIdempotent(t *testing.T) {
	home, _ := runStandaloneInit(t, "claude-code")
	first, err := devconfig.Load(filepath.Join(home, "claude-code", "dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	a, _, e := standaloneTestApp(t)
	if code := a.run([]string{"init", "--provider", "claude-code", "--standalone"}); code != exitOK {
		t.Fatalf("second init --standalone exit = %d; stderr=%q", code, e.String())
	}
	second, err := devconfig.Load(filepath.Join(home, "claude-code", "dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	if first.DID != second.DID || first.AgentID != second.AgentID {
		t.Fatalf("re-running init minted a new identity: %+v then %+v", first, second)
	}
}

func TestInitStandaloneLeavesTheWarnDefaultInForce(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	p, err := devconfig.ResolveLocalConstraintsPolicyFor("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if p.Action != devconfig.LocalActionNotify {
		t.Fatalf("standalone local constraints action = %q, want notify", p.Action)
	}
}

// The desktop app re-runs init on every update, so a developer's own Block
// has to survive repeated standalone inits, and init has to leave a tool that
// never chose an action without one.
func TestInitStandaloneRerunKeepsAnExplicitBlock(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	if code, _, errb := configRun(t, `{"provider":"claude-code","changes":{"local_constraints.action":"block"}}`, "set", "--json"); code != exitOK {
		t.Fatalf("choose block: %s", errb)
	}
	for run := 1; run <= 2; run++ {
		initStandalone(t, "claude-code")
		p, err := devconfig.ResolveLocalConstraintsPolicyFor("claude-code")
		if err != nil || p.Action != devconfig.LocalActionBlock || !p.Enabled {
			t.Fatalf("after standalone init run %d: policy = %+v, %v; want enabled block", run, p, err)
		}
	}
}

func TestInitStandaloneNeverWritesTheGoalAction(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	for run := 1; run <= 2; run++ {
		initStandalone(t, "claude-code")
		if raw := toolDevJSON(t, "claude-code"); strings.Contains(string(raw), `"action"`) {
			t.Fatalf("after standalone init run %d dev.json carries an action:\n%s", run, raw)
		}
	}
}

func TestInitStandaloneStillRequiresAProvider(t *testing.T) {
	isolateHomeUnbound(t)
	a, _, e := standaloneTestApp(t)
	if code := a.run([]string{"init", "--standalone"}); code == exitOK {
		t.Fatal("init --standalone without --provider succeeded")
	}
	if !strings.Contains(e.String(), "--provider is required") {
		t.Errorf("stderr = %q", e.String())
	}
}

// A tool that already carries a registered agent keeps it when switched to
// standalone: its credentials stay in .env, and a later login claims that
// agent by its id.
func TestInitStandaloneKeepsARegisteredAgentID(t *testing.T) {
	home := isolateStandaloneHome(t)
	const registered = "6f1c2e7a-4b3d-4e8f-9a01-23456789abcd"
	cfgPath := filepath.Join(home, "claude-code", "dev.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteConfig(cfgPath, devconfig.Update{AgentID: registered}); err != nil {
		t.Fatal(err)
	}

	out := initStandalone(t, "claude-code")

	cfg, err := devconfig.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AgentID != registered {
		t.Fatalf("dev.json agent_id = %q, want the registered %q kept", cfg.AgentID, registered)
	}
	if cfg.Mode != devconfig.ModeStandalone {
		t.Errorf("dev.json mode = %q, want standalone", cfg.Mode)
	}
	if !strings.Contains(out, registered) {
		t.Errorf("summary does not name the kept agent id:\n%s", out)
	}
}
