package hookflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/assemble"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// powerShellChanges shares the reader used by self-protection. A destination
// alone says nothing about the bytes written, even for a literal cmdlet.
func powerShellChanges(cwd, tool string, input json.RawMessage) constraints.MCPEffect {
	var result constraints.MCPEffect
	command, ok := shellcmd.FromToolInput(input)
	incomplete := !ok || strings.TrimSpace(command) == "" || len(command) > constraints.MaxCheckedCommandBytes
	if !incomplete {
		home, _ := os.UserHomeDir()
		result.ReadPowerShellDiscards(command, cwd, home)
		changes, unread, partial := assemble.PathChanges(assemble.Call{Tool: tool, Input: input, Command: command, CWD: cwd, Home: home})
		incomplete = partial || len(unread) > 0
		for _, e := range changes {
			path := e.Target.Path
			if !filepath.IsAbs(path) || e.TargetState != effects.TargetStateKnown {
				incomplete = true
				continue
			}
			op := constraints.OpWrite
			if e.Kind == effects.KindDelete {
				op = constraints.OpDelete
			}
			change := constraints.FileChange{Op: op, Path: path, CanonicalPath: constraints.Canonical(path),
				Coverage: constraints.CoveragePathOnly, Reason: "PowerShell shows the path but not the complete change"}
			if partial || e.Cond || e.LinkTarget || e.RoleState != effects.RoleStateKnown {
				result.PossibleTargets = append(result.PossibleTargets, change)
			} else {
				result.Changes = append(result.Changes, change)
			}
		}
	}
	if incomplete {
		result.PathCoverageIncomplete = true
		result.UnknownDestination = true
		result.PossibleTargets = append(result.PossibleTargets, constraints.FileChange{
			Op: constraints.OpWrite, Coverage: constraints.CoverageUnavailable, Reason: "a PowerShell destination cannot be resolved",
		})
	}
	if len(result.PossibleTargets) > 0 {
		result.ClassifiedBy = constraints.ClassifiedUnknown
	}
	return result
}

// A rule can name one specific way of publishing, even in a longer script.
func powerShellCritical(in PerCallInput) (items []*alwaysAskItem, acts []string) {
	home, _ := os.UserHomeDir()
	publications, loss := safety.PowerShellLosses(in.Tool, in.Input, in.Cwd, home)
	if len(publications) > 0 {
		items = append(items, publishes)
	}
	for _, call := range publications {
		act := callPublishAct(call)
		if act == "" {
			act = unreadPublishAct(call)
		}
		acts = append(acts, act)
	}
	if loss {
		items = append(items, cannotBeUndone)
	}
	return items, acts
}
