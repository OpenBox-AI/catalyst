package claudecode

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
)

// ScanArtifactDescriptors describes the fixed Claude Code scan surfaces. Roots
// must already be canonicalized and capped by the scanner.
func ScanArtifactDescriptors(home string, getenv func(string) string, roots []string, goos string) ([]systemscan.ArtifactDescriptor, []string) {
	dir, state := devconfig.ClaudeConfigPaths(home, getenv)
	descriptors := []systemscan.ArtifactDescriptor{
		{Path: filepath.Join(dir, "settings.json"), Scope: "user", Label: ".claude/settings.json", Kind: systemscan.HookCommand, Parse: scanHooks, Evidence: true, OwnsHook: ownsScanHook},
		{Path: state, Scope: "user", Label: ".claude.json", Kind: systemscan.MCPLaunchCommand, Parse: scanMCP, Evidence: true},
		{Path: filepath.Join(dir, "CLAUDE.md"), Scope: "user", Label: ".claude/CLAUDE.md", Kind: systemscan.Instruction},
		{Path: filepath.Join(dir, "skills"), Scope: "user", Label: ".claude/skills/*/SKILL.md", Kind: systemscan.Skill, SkillRoot: true},
	}
	gaps := []string{
		"claude_managed_mdm_registry", "claude_managed_server_policy", "claude_managed_drop_ins", "claude_additional_instructions",
	}
	if managed := devconfig.ManagedHooksFileFor("claude-code", goos).Path; managed != "" {
		descriptors = append(descriptors, systemscan.ArtifactDescriptor{
			Path: managed, Scope: "managed", Label: "managed-settings.json", Kind: systemscan.HookCommand, Parse: scanHooks, Evidence: true, OwnsHook: ownsScanHook,
		})
	} else {
		gaps = append(gaps, "claude_managed_unsupported_os")
	}
	if len(roots) > 0 {
		descriptors = append(descriptors, systemscan.ArtifactDescriptor{
			Path: state, Scope: "project", Label: ".claude.json", Kind: systemscan.MCPLaunchCommand, Parse: scanLocalMCP(roots),
		})
	}
	for _, root := range roots {
		descriptors = append(descriptors,
			systemscan.ArtifactDescriptor{Path: filepath.Join(root, ".claude", "settings.json"), Scope: "project", Label: ".claude/settings.json", Kind: systemscan.HookCommand, Parse: scanHooks},
			systemscan.ArtifactDescriptor{Path: ProjectSettingsPath(root), Scope: "project", Label: ".claude/settings.local.json", Kind: systemscan.HookCommand, Parse: scanHooks},
			systemscan.ArtifactDescriptor{Path: filepath.Join(root, ".mcp.json"), Scope: "project", Label: ".mcp.json", Kind: systemscan.MCPLaunchCommand, Parse: scanMCP},
			systemscan.ArtifactDescriptor{Path: filepath.Join(root, "CLAUDE.md"), Scope: "project", Label: "CLAUDE.md", Kind: systemscan.Instruction},
			systemscan.ArtifactDescriptor{Path: filepath.Join(root, ".claude", "CLAUDE.md"), Scope: "project", Label: ".claude/CLAUDE.md", Kind: systemscan.Instruction},
			systemscan.ArtifactDescriptor{Path: filepath.Join(root, ".claude", "skills"), Scope: "project", Label: ".claude/skills/*/SKILL.md", Kind: systemscan.Skill, SkillRoot: true},
		)
	}
	return descriptors, gaps
}

func ownsScanHook(command string) bool {
	_, rest, ok := splitEngineToken(strings.TrimSpace(command))
	return ok && slices.Contains(HookInvocationMarkers(), rest)
}

func scanHooks(data []byte) ([]systemscan.Projection, error) {
	hooks, err := devconfig.ParseScanHooks(data)
	if err != nil {
		return nil, err
	}
	var projections []systemscan.Projection
	for _, h := range hooks {
		switch {
		case h.Type == "command" && h.Command != "":
			projections = append(projections, systemscan.Projection{Kind: systemscan.HookCommand, Text: h.Text(), Selector: h.Selector})
		case h.Type == "command":
			return nil, devconfig.ErrMalformedScanConfig
		default:
			projections = append(projections, systemscan.Projection{Kind: systemscan.HookCommand, Gap: "claude_non_command_hook"})
		}
	}
	return projections, nil
}

func scanMCP(data []byte) ([]systemscan.Projection, error) {
	return systemscan.ProjectMCP(data, "claude_unsupported_mcp_identity")
}

func scanLocalMCP(roots []string) func([]byte) ([]systemscan.Projection, error) {
	roots = slices.Clone(roots)
	slices.Sort(roots)
	return func(data []byte) ([]systemscan.Projection, error) {
		var doc *struct {
			Projects map[string]json.RawMessage `json:"projects"`
		}
		if json.Unmarshal(data, &doc) != nil || doc == nil {
			return nil, devconfig.ErrMalformedScanConfig
		}
		var projections []systemscan.Projection
		for _, root := range roots {
			raw, ok := doc.Projects[root]
			if !ok {
				continue
			}
			current, err := scanMCP(raw)
			if err != nil {
				return nil, err
			}
			for i := range current {
				current[i].Root = root
				current[i].Selector = fmt.Sprintf("projects[%q].%s", root, current[i].Selector)
			}
			projections = append(projections, current...)
		}
		return projections, nil
	}
}
