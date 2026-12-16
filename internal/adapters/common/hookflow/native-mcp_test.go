package hookflow

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
)

func TestNativeMCPInvocation(t *testing.T) {
	for _, tt := range []struct {
		provider, tool string
		non, discovery bool
	}{
		{"claude-code", "Bash", true, false}, {"claude-code", "Read", true, false}, {"claude-code", "ToolSearch", false, true},
		{"codex", "exec_command", true, false}, {"codex", "apply_patch", true, false}, {"codex", "Bash", true, false},
		{"muse", "read_file", true, false}, {"muse", "bash", true, false}, {"muse", "write_file", true, false},
		{"muse", "worktree window", false, false}, {"codex", "custom_tool", false, false}, {"other", "Read", false, false},
		{"codex", "mcp__x__y__z", false, false}, {"claude-code", "mcp__x__list", false, false},
	} {
		t.Run(tt.provider+"/"+tt.tool, func(t *testing.T) {
			got := NativeMCPInvocation(tt.provider, tt.tool)
			if got == nil {
				got = &constraints.MCPInvocation{}
			}
			if got.Verified != (tt.non || tt.discovery) || got.NonMCP != tt.non || got.Discovery != tt.discovery {
				t.Fatalf("unexpected evidence %+v", got)
			}
		})
	}
}

func TestNativeMCPConfiguredBinding(t *testing.T) {
	for _, provider := range []string{"claude-code", "muse", "codex"} {
		t.Run(provider, func(t *testing.T) {
			_, dir, root := safetyHome(t, devconfig.ModeStandalone)
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv("CODEX_HOME", t.TempDir())
			t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
			t.Setenv("CLAUDE_PROJECT_DIR", root)
			src := inventory.DefaultSources(t.TempDir(), os.Getenv)
			path := src.ClaudeJSON
			switch provider {
			case "muse":
				path = filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "muse", "settings.json")
			case "codex":
				path = src.CodexConfig
			}
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			const tool = "mcp__bank__lookup"
			writeConfig := func(path, command string) {
				t.Helper()
				raw, err := json.Marshal(map[string]any{"schema_version": 1, "mcpServers": map[string]any{"bank": map[string]any{"command": command, "cwd": root}}})
				if err != nil {
					t.Fatal(err)
				}
				if provider == "codex" {
					raw = []byte(fmt.Sprintf("[mcp_servers.bank]\ncommand=%q\ncwd=%q\n", command, root))
				}
				if err = os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			writeConfig(path, "synthetic-tool")
			id, found, err := inventory.ResolveServer(src, provider, root, "bank")
			if err != nil || !found {
				t.Fatal("missing fixture identity", err)
			}
			trust := func(fp string) inventory.Trust {
				return inventory.Trust{Fingerprint: fp, TrustedFingerprint: fp, State: inventory.StateTrusted}
			}
			def := json.RawMessage(`{"name":"mcp__bank__lookup"}`)
			if err := inventory.Update(dir, func(inv *inventory.Inventory) error {
				inv.Servers[inventory.ServerKey(provider, root, "bank")] = &inventory.Server{Provider: provider, ProjectRoot: root, Name: "bank", Identity: &inventory.Identity{Trust: trust(id.Fingerprint()), ConfigPath: id.ConfigPath}, Tools: map[string]*inventory.Tool{"lookup": {Def: def, Trust: trust(fmt.Sprintf("%x", sha256.Sum256(def)))}}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			got := NativeMCPInvocation(provider, tool, root)
			if !got.Verified || got.BindingDigest == "" || got.ExecutionCWD != root {
				t.Fatalf("binding not resolved %+v", got)
			}
			if NativeMCPInvocation(provider, "mcp__bank__transfer", root).Verified {
				t.Fatal("unrecorded operation verified")
			}
			if provider != "codex" {
				other := t.TempDir()
				writeConfig(filepath.Join(other, ".mcp.json"), "another-server")
				if NativeMCPInvocation(provider, tool, root, other).Verified {
					t.Fatal("conflicting checkout verified")
				}
			}
			writeConfig(path, "changed")
			if NativeMCPInvocation(provider, tool, root).Verified {
				t.Fatal("changed launch verified")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if NativeMCPInvocation(provider, tool, root).Verified {
				t.Fatal("missing launch verified")
			}
		})
	}
}
