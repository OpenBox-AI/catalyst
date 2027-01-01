package hookflow

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// normaliseCall is constraints.NormaliseCall with what this machine knows
// about the session's MCP tools (mcpFacts).
func normaliseCall(scope constraints.Scope, cwd, tool string, input json.RawMessage) ([]constraints.FileChange, *constraints.ExternalAction) {
	e := classifyCall(scope, cwd, tool, input)
	return e.Changes, e.External
}

// classifyCall is normaliseCall with the evidence that decided.
func classifyCall(scope constraints.Scope, cwd, tool string, input json.RawMessage) constraints.MCPEffect {
	if check.KindOf(tool) == check.KindPowerShell {
		return powerShellChanges(cwd, tool, input)
	}
	return constraints.ClassifyCall(tool, input, cwd, nil, mcpFacts(scope.Provider, cwd, scope.Checkout))
}

// builtinFileEffects maps the shared MCP classification to the evidence that
// path-based safety checks can use. Native reads retain their structured
// provider fields and shell checks continue to use the shared shell parser.
type builtinFileEffects struct {
	scope constraints.Scope
	home  string
}

func (b builtinFileEffects) Changes(tool, toolName string, input json.RawMessage, cwd string) ([]check.FileChange, error) {
	if check.KindOf(tool) != check.KindMCP {
		return (check.DirectPaths{Home: b.home}).Changes(tool, toolName, input, cwd)
	}
	effect := classifyCall(b.scope, cwd, tool, input)
	var files []check.FileChange
	incomplete := effect.UnknownDestination || effect.PathCoverageIncomplete
	add := func(changes []constraints.FileChange, possible bool) {
		for _, change := range changes {
			if change.Path != "" {
				files = append(files, check.FileChange{
					Path: change.Path, CanonicalPath: change.CanonicalPath, Op: change.Op,
					Coverage: change.Coverage, Possible: possible,
				})
			} else {
				incomplete = incomplete || change.Coverage == constraints.CoverageUnavailable
			}
			if change.OldPath != "" {
				files = append(files, check.FileChange{Path: change.OldPath, CanonicalPath: change.OldCanonicalPath,
					Op: change.Op, Coverage: change.Coverage, Possible: possible})
			}
		}
	}
	add(effect.Changes, false)
	add(effect.PossibleTargets, true)
	if incomplete {
		return files, errors.New("MCP file effect unavailable")
	}
	return files, nil
}

// mergeMCPDefinitions keeps observed tool annotations available to local
// and Organization rules. Inventory observations do not enter the ATR verdict.
func mergeMCPDefinitions(logger *log.Logger, dir string) {
	if _, err := os.Stat(filepath.Join(dir, inventory.FactsFile)); errors.Is(err, os.ErrNotExist) {
		return
	}
	if err := inventory.Update(dir, func(inv *inventory.Inventory) error {
		_, err := inv.MergeFacts(dir, time.Now())
		return err
	}); err != nil {
		logger.Printf("safety: cannot merge observed MCP definitions: %v", err)
	}
}

// mcpFacts tells a call's classification where an MCP server runs and what
// its tool's definition declares. Where is a label, never a gate: a server
// is remote only when its entry is remote from every directory the agent
// may have been started in (the directory Claude Code names, the call's
// cwd, the session's checkout), local when any of them runs it here. The
// hints are those of the tool's latest definition the transport lane saw
// (inventory.json in the safety directory). Both are read when an MCP call
// asks, never cached.
func mcpFacts(provider string, roots ...string) constraints.MCPFacts {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	if provider == "claude-code" {
		roots = append(roots, os.Getenv("CLAUDE_PROJECT_DIR"))
	}
	var dirs []string
	for _, r := range roots {
		if r != "" && !slices.Contains(dirs, r) {
			dirs = append(dirs, r)
		}
	}
	src := inventory.DefaultSources(home, os.Getenv)
	return func(server, tool string) constraints.MCPTool {
		t := constraints.MCPTool{Where: mcpWhere(src, provider, dirs, server)}
		if h, ok := toolHints(provider, server, tool, dirs); ok {
			t.Annotated, t.ReadOnlyKnown = true, h.ReadOnlyKnown
			t.ReadOnly, t.Destructive, t.OpenWorld = h.ReadOnly, h.Destructive, h.OpenWorld
		}
		return t
	}
}

// mcpWhere is where server runs, seen from every start directory: remote
// when remote from all of them, local when any runs it here, "" unknown.
func mcpWhere(src inventory.ConfigSources, provider string, dirs []string, server string) string {
	if len(dirs) == 0 {
		dirs = []string{""} // the user scope alone
	}
	remote := true
	for _, dir := range dirs {
		switch inventory.Transport(src, provider, dir, server) {
		case inventory.TransportLocal:
			return constraints.WhereLocalServer
		case inventory.TransportRemote:
		default:
			remote = false
		}
	}
	if remote {
		return constraints.WhereRemote
	}
	return ""
}

// maxInventoryRead bounds the inventory read for one call's hints.
const maxInventoryRead = 8 << 20

// toolHints reads the tool's declared hints from the inventory.
func toolHints(provider, server, tool string, roots []string) (inventory.Hints, bool) {
	home, err := devconfig.Home()
	if err != nil {
		return inventory.Hints{}, false
	}
	inv, err := inventory.LoadBounded(store.Dir(home), maxInventoryRead)
	if err != nil {
		return inventory.Hints{}, false
	}
	return inv.ToolHints(provider, server, tool, roots...)
}
