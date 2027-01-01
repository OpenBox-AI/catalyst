package hookflow

import (
	"os"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// NativeMCPInvocation accepts only the host's tool identity. Arguments and
// tool descriptions cannot attest to a binding or exclude a rule.
func NativeMCPInvocation(provider, tool string, roots ...string) *constraints.MCPInvocation {
	switch provider {
	case "claude-code", "codex", "muse":
	default:
		return nil
	}
	if provider == "claude-code" && tool == "ToolSearch" {
		return &constraints.MCPInvocation{Verified: true, Discovery: true}
	}
	switch check.KindOf(tool) {
	case check.KindFile, check.KindFileWrite, check.KindShell, check.KindPowerShell:
		return &constraints.MCPInvocation{Verified: true, NonMCP: true}
	}
	if provider == "muse" {
		switch tool {
		case "read_file", "write_file", "edit_file", "search", "bash_input":
			return &constraints.MCPInvocation{Verified: true, NonMCP: true}
		}
	}
	server, operation, ok := check.SplitMCP(tool)
	if !ok {
		return nil
	}
	facts := &constraints.MCPInvocation{Server: server, Operation: operation}
	sel := constraints.MCPSelector{Version: 1, Server: server, Operation: operation}
	if sel.Validate() != nil || len(roots) == 0 || !filepath.IsAbs(roots[0]) {
		return facts
	}
	home, err := devconfig.Home()
	if err != nil {
		return facts
	}
	user, err := os.UserHomeDir()
	if err != nil || user == "" {
		return facts
	}
	src := inventory.DefaultSources(user, os.Getenv)
	root := roots[0]
	binding, found, err := inventory.ResolveServer(src, provider, root, server)
	if err != nil || !found {
		return facts
	}
	if provider == "claude-code" {
		roots = append(roots, os.Getenv("CLAUDE_PROJECT_DIR"))
	}
	for _, other := range roots[1:] {
		if other == "" || other == root {
			continue
		}
		alternate, found, err := inventory.ResolveServer(src, provider, other, server)
		if err != nil || !found || alternate.ConfigPath != binding.ConfigPath || alternate.Fingerprint() != binding.Fingerprint() {
			return facts
		}
	}
	facts.BindingDigest = binding.OperationDigest(store.Dir(home), maxInventoryRead, provider, root, server, operation)
	facts.Verified = facts.BindingDigest != ""
	if facts.Verified && binding.RunsIn(root) {
		facts.ExecutionCWD = root
	}
	return facts
}
