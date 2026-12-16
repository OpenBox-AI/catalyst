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
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devinit"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
)

// snapshotHome reads every regular file under home except the ones named in
// skip (paths relative to home). A switch between modes may rewrite only the
// tool's dev.json; anything else changing is local data lost or uploaded.
func snapshotHome(t *testing.T, home string, skip ...string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, _ := filepath.Rel(home, p)
		for _, s := range skip {
			if rel == s {
				return nil
			}
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[rel] = b
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", home, err)
	}
	return out
}

func diffSnapshots(t *testing.T, what string, before, after map[string][]byte) {
	t.Helper()
	for p, b := range before {
		a, ok := after[p]
		switch {
		case !ok:
			t.Errorf("%s removed %s", what, p)
		case !bytes.Equal(a, b):
			t.Errorf("%s rewrote %s", what, p)
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			t.Errorf("%s created %s", what, p)
		}
	}
}

func modeOf(t *testing.T, home, tool string) string {
	t.Helper()
	cfg, err := devconfig.Load(filepath.Join(home, tool, "dev.json"))
	if err != nil {
		t.Fatalf("read %s dev.json: %v", tool, err)
	}
	return cfg.Mode
}

// seedLocalData writes what a standalone developer accumulates: a personal
// rule file and local acknowledgements.
func seedLocalData(t *testing.T, home string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, localcore.UserRuleFile), []byte("version: 1\nrules: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "standalone", "acks.json"), []byte(`{"acknowledgements":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

// registerOverStandalone is `openbox auth` then `openbox init --provider
// <tool>` on a standalone install, registering the test-only fake core's
// agent identity: the tool gets a registered agent and its
// credentials, and stays standalone until the agent is linked.
func registerOverStandalone(t *testing.T, home, tool string) {
	t.Helper()
	seedStoredLogin(t)
	a, out, errb := testApp(nil)
	reg := &fakeReg{reg: &backend.Registration{
		AgentID:   fakecore.AgentID(),
		AgentName: "dev-" + tool,
		APIKey:    fakecore.APIKey(),
		Identity:  backend.WorkloadIdentityInfo{Method: devconfig.IdentityMethodKeycloakWorkload, Kid: "kid-v3"},
	}}
	a.newRegistrar = func(_, _, _ string) devinit.Registrar { return reg }
	a.newPrompt = declineAdopt(t)
	if code := a.run([]string{"init", "--provider", tool}); code != exitOK {
		t.Fatalf("init over a standalone install exit = %d; stdout=%s stderr=%s", code, out, errb)
	}
	if got := modeOf(t, home, tool); got != devconfig.ModeStandalone {
		t.Fatalf("after registration mode = %q; the install must stay standalone until the agent is linked", got)
	}
	if id := agentIDFromStore(t, home, tool); id != fakecore.AgentID() {
		t.Fatalf("after registration agent_id = %q, want the registered agent", id)
	}
}

func fakeLinkDeps(claimErr error) loginDeps {
	return loginDeps{
		agents: registeredAgents,
		login:  func(context.Context) (string, error) { return "user-jwt", nil },
		nonce:  func(_ context.Context, tool string) (string, error) { return "nonce-" + tool, nil },
		claim:  func(context.Context, string, string, string) error { return claimErr },
	}
}

func TestConnectSwitchStandaloneToCloudAndBack(t *testing.T) {
	for _, tool := range []string{"claude-code", "codex"} {
		t.Run(tool, func(t *testing.T) {
			home, _ := runStandaloneInit(t, tool)
			seedLocalData(t, home)
			registerOverStandalone(t, home, tool)

			devJSON := filepath.Join(tool, "dev.json")
			before := snapshotHome(t, home, devJSON)
			a, out, errb := testApp(nil)
			if code := a.claimAgents(context.Background(), fakeLinkDeps(nil)); code != exitOK {
				t.Fatalf("auth --login exit = %d; stderr=%s", code, errb)
			}
			if got := modeOf(t, home, tool); got != devconfig.ModeCloud {
				t.Fatalf("after a linked sign-in mode = %q, want cloud", got)
			}
			if got, err := devconfig.ResolveModeFor(tool); err != nil || got != devconfig.ModeCloud {
				t.Fatalf("resolved mode = %q (%v), want cloud", got, err)
			}
			diffSnapshots(t, "the switch to cloud", before, snapshotHome(t, home, devJSON))
			if _, err := os.Stat(identity.Path(home)); err != nil {
				t.Errorf("the local identity must be left in place: %v", err)
			}
			for _, want := range []string{
				tool + ": switched from standalone to cloud mode",
				"rules.yaml",
				"local-only in cloud mode",
				".openbox/constraints.yaml",
				"synced by the server",
				filepath.Join(home, "standalone"),
				"not uploaded",
				"session memory",
			} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("stdout lacks %q:\n%s", want, out)
				}
			}

			// Back to standalone: the saved login and the tool's
			// credentials are left exactly as they were.
			orgEnv, err := devconfig.OrgEnvFilePath()
			if err != nil {
				t.Fatal(err)
			}
			toolEnv, err := devconfig.EnvFilePathFor(tool)
			if err != nil {
				t.Fatal(err)
			}
			loginBefore, toolBefore := readFile(t, orgEnv), readFile(t, toolEnv)
			if !strings.Contains(string(loginBefore), devconfig.EnvLoginRefreshToken) {
				t.Fatalf("fixture has no saved login in %s", orgEnv)
			}
			s, _, serr := standaloneTestApp(t)
			if code := s.run([]string{"init", "--provider", tool, "--standalone"}); code != exitOK {
				t.Fatalf("init --standalone on a cloud install exit = %d; stderr=%s", code, serr)
			}
			if got := modeOf(t, home, tool); got != devconfig.ModeStandalone {
				t.Fatalf("after init --standalone mode = %q, want standalone", got)
			}
			if !bytes.Equal(readFile(t, orgEnv), loginBefore) {
				t.Errorf("init --standalone changed the saved login in %s", orgEnv)
			}
			if !bytes.Equal(readFile(t, toolEnv), toolBefore) {
				t.Errorf("init --standalone changed %s's credentials in %s", tool, toolEnv)
			}
		})
	}
}

// A sign-in whose claim is refused links nothing, so the install stays
// standalone: switching would leave hooks talking to an agent nobody owns.
func TestConnectSwitchKeepsStandaloneWhenTheClaimFails(t *testing.T) {
	home, _ := runStandaloneInit(t, "claude-code")
	registerOverStandalone(t, home, "claude-code")
	a, out, _ := testApp(nil)
	if code := a.claimAgents(context.Background(), fakeLinkDeps(&backend.APIError{StatusCode: 401})); code == exitOK {
		t.Fatal("a refused claim reported success")
	}
	if got := modeOf(t, home, "claude-code"); got != devconfig.ModeStandalone {
		t.Fatalf("mode = %q after a refused claim, want standalone", got)
	}
	if strings.Contains(out.String(), "switched") {
		t.Fatalf("stdout claims a switch:\n%s", out)
	}
}

// A cloud install that signs in is not rewritten: the switch touches only a
// tool whose dev.json says standalone.
func TestConnectSwitchLeavesACloudInstallAlone(t *testing.T) {
	home := isolateHomeUnbound(t)
	clearAgentEnv(t)
	cfg := filepath.Join(home, "claude-code", "dev.json")
	if err := devconfig.WriteConfig(cfg, devconfig.Update{AgentID: "srv-agent-1"}); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, cfg)
	a, out, _ := testApp(nil)
	a.switchToCloud([]string{"claude-code"})
	if !bytes.Equal(readFile(t, cfg), before) {
		t.Fatal("a cloud install's dev.json was rewritten")
	}
	if out.Len() != 0 {
		t.Fatalf("stdout = %q, want nothing", out)
	}
}

// A standalone install with no registered agent cannot be linked yet; the
// refusal names the two commands that register one.
func TestConnectSwitchTellsAStandaloneInstallHowToRegister(t *testing.T) {
	runStandaloneInit(t, "claude-code")
	a, _, errb := testApp(nil)
	if code := a.claimAgents(context.Background(), fakeLinkDeps(nil)); code == exitOK {
		t.Fatal("linking succeeded with no registered agent")
	}
	for _, want := range []string{"standalone", "openbox auth", "openbox init --provider claude-code"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("stderr lacks %q: %s", want, errb)
		}
	}
}

func readFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return b
}
