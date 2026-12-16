package hookflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
)

// standaloneInstall is a standalone install as `openbox init --standalone`
// leaves it: a local identity under the OpenBox home and a dev.json naming
// the mode and the local agent id.
func standaloneInstall(t *testing.T) (home string, id identity.Identity) {
	t.Helper()
	home = standaloneEnv(t)
	id, err := identity.Ensure(home)
	if err != nil {
		t.Fatal(err)
	}
	cfg := `{"mode":"standalone","agent_id":"` + id.AgentID + `"}`
	if err := os.WriteFile(os.Getenv(devconfig.EnvConfigPath), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvAgentID, "")
	os.Unsetenv(devconfig.EnvAgentID)
	t.Setenv(devconfig.EnvOrgConstraints, "")
	os.Unsetenv(devconfig.EnvOrgConstraints)
	t.Setenv("OPENBOX_SESSION_DIR", t.TempDir())
	return home, id
}

func TestOrgGateStandaloneFields(t *testing.T) {
	home, id := standaloneInstall(t)
	defer devconfig.Pin()()
	root := filepath.Join(t.TempDir(), "My Project")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	g := NewOrgGate("claude-code", "sess-1", root, root, nil,
		func(string) string { return "" }, func(string) string { return "main" })
	if g == nil {
		t.Fatal("NewOrgGate returned nil in standalone")
	}
	src, ok := g.Source.(localcore.FileSource)
	if !ok {
		t.Fatalf("Source = %T, want localcore.FileSource", g.Source)
	}
	if src.Home != home || src.AgentID != id.AgentID || src.RepoRoot != g.Scope.Checkout {
		t.Fatalf("FileSource = %+v", src)
	}
	if _, ok := g.Ack.(*localcore.AckStore); !ok {
		t.Fatalf("Ack = %T, want *localcore.AckStore", g.Ack)
	}
	repo := g.repo()
	if !strings.HasPrefix(repo, "local/") || !strings.HasSuffix(repo, "/my-project") || src.Repo != repo {
		t.Fatalf("repo fallback = %q (source %q), want local/<user>/my-project", repo, src.Repo)
	}

	// A checkout with a remote keeps its remote identity.
	g = NewOrgGate("claude-code", "sess-1", root, root, nil,
		func(string) string { return "github.com/Acme/App" }, func(string) string { return "main" })
	if g == nil || g.repo() != "github.com/acme/app" {
		t.Fatalf("remote repo = %v", g)
	}
}

func TestOrgGateCloudHasNoLocalFields(t *testing.T) {
	isolateConfig(t)
	t.Setenv(devconfig.EnvHome, t.TempDir())
	t.Setenv(devconfig.EnvAgentID, "agent-1")
	t.Setenv(devconfig.EnvMode, "")
	os.Unsetenv(devconfig.EnvMode)
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "absent.json"))
	defer devconfig.Pin()()
	root := t.TempDir()
	g := NewOrgGate("claude-code", "sess-1", root, root, nil,
		func(string) string { return orgTestRepo }, func(string) string { return "main" })
	if g == nil {
		t.Fatal("cloud org gate is nil")
	}
	if g.Source != nil || g.Ack != nil {
		t.Fatalf("cloud org gate carries local fields: %T %T", g.Source, g.Ack)
	}
	if g2 := NewOrgGate("claude-code", "sess-1", root, root, nil,
		func(string) string { return "" }, func(string) string { return "main" }); g2 != nil && g2.repo() != "" {
		t.Fatalf("cloud mode invented a repo: %q", g2.repo())
	}
}

// TestOrgGateStandaloneWithoutIdentityStillAppliesRules a standalone dev.json
// that names no agent, with no identity file yet, still gets its rule files:
// the local identity is minted and keys them.
func TestOrgGateStandaloneWithoutIdentityStillAppliesRules(t *testing.T) {
	home := standaloneEnv(t)
	if err := os.WriteFile(os.Getenv(devconfig.EnvConfigPath), []byte(`{"mode":"standalone"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvAgentID, "")
	os.Unsetenv(devconfig.EnvAgentID)
	t.Setenv(devconfig.EnvOrgConstraints, "")
	os.Unsetenv(devconfig.EnvOrgConstraints)
	t.Setenv("OPENBOX_SESSION_DIR", t.TempDir())
	defer devconfig.Pin()()
	root := t.TempDir()
	g := NewOrgGate("claude-code", "sess-noid", root, root, nil,
		func(string) string { return "" }, func(string) string { return "main" })
	if g == nil {
		t.Fatal("NewOrgGate returned nil for a standalone install with no agent id")
	}
	id, err := identity.Load(home)
	if err != nil {
		t.Fatalf("the local identity was not minted: %v", err)
	}
	if src, ok := g.Source.(localcore.FileSource); !ok || src.AgentID != id.AgentID {
		t.Fatalf("Source = %+v, want rule files keyed on the minted identity", g.Source)
	}
}
