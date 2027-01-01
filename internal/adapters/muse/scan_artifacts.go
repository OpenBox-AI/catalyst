package muse

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
)

// ScanArtifactDescriptors describes Muse hook settings, local MCP launches,
// instruction files and skills. The instruction and skill locations are the ones
// Muse Code documents (https://dev.meta.ai/docs/muse-code/configuration and
// https://dev.meta.ai/docs/muse-code/extending#skills, read on 2026-12-30, when
// 1.4 was current). Those pages name no version, no file for a user's own rules
// and no folder for the skills of a plugin, so both stay coverage gaps.
//
// Muse uses only the first instruction file it finds in a folder. All of them are
// scanned, since removing one brings the next into use.
func ScanArtifactDescriptors(home string, getenv func(string) string, roots []string) ([]systemscan.ArtifactDescriptor, []string) {
	// Muse reads each file under XDG_CONFIG_HOME when that holds it, else under ~/.config.
	configs := []string{filepath.Dir(settingsPath(home))}
	if getenv != nil {
		if xdg := filepath.Join(getenv("XDG_CONFIG_HOME"), "muse"); filepath.IsAbs(xdg) && xdg != configs[0] {
			configs = append(configs, xdg)
		}
	}
	var descriptors []systemscan.ArtifactDescriptor
	for _, config := range configs {
		settings := filepath.Join(config, "settings.json")
		descriptors = append(descriptors,
			systemscan.ArtifactDescriptor{Path: settings, Scope: "user", Label: "settings.json", Kind: systemscan.HookCommand, Parse: scanHooks, Evidence: true, OwnsHook: ownsScanHook},
			systemscan.ArtifactDescriptor{Path: settings, Scope: "user", Label: "settings.json", Kind: systemscan.MCPLaunchCommand, Parse: scanMCP, Evidence: true},
			systemscan.ArtifactDescriptor{Path: filepath.Join(config, "skills"), Scope: "user", Label: "muse/skills/*/SKILL.md", Kind: systemscan.Skill, SkillRoot: true},
		)
	}
	descriptors = append(descriptors, []systemscan.ArtifactDescriptor{
		{Path: filepath.Join(home, ".agents", "skills"), Scope: "user", Label: ".agents/skills/*/SKILL.md", Kind: systemscan.Skill, SkillRoot: true, Shared: true},
		{Path: filepath.Join(home, ".claude", "skills"), Scope: "user", Label: ".claude/skills/*/SKILL.md", Kind: systemscan.Skill, SkillRoot: true, Shared: true},
		{Path: filepath.Join(devconfig.CodexHome(home, getenv), "skills"), Scope: "user", Label: "skills/*/SKILL.md", Kind: systemscan.Skill, SkillRoot: true, Shared: true},
	}...)
	for _, root := range roots {
		descriptors = append(descriptors, systemscan.ArtifactDescriptor{
			Path: filepath.Join(root, ".mcp.json"), Scope: "project", Label: ".mcp.json", Kind: systemscan.MCPLaunchCommand, Parse: scanMCP,
		})
		// The last one is the project memory's index, which Muse loads even in a
		// project the developer has not trusted.
		for _, file := range []string{"AGENTS.md", "CLAUDE.md", ".agents/AGENTS.md", ".claude/CLAUDE.md", ".agents/memory/MEMORY.md"} {
			descriptors = append(descriptors, systemscan.ArtifactDescriptor{
				Path: filepath.Join(root, filepath.FromSlash(file)), Scope: "project", Label: file, Kind: systemscan.Instruction,
			})
		}
		for _, dir := range []string{".agents", ".claude", ".codex"} {
			descriptors = append(descriptors, systemscan.ArtifactDescriptor{
				Path: filepath.Join(root, dir, "skills"), Scope: "project", Label: dir + "/skills/*/SKILL.md", Kind: systemscan.Skill, SkillRoot: true,
			})
		}
	}
	return descriptors, []string{"muse_instructions", "muse_skills"}
}

func scanMCP(data []byte) ([]systemscan.Projection, error) {
	return systemscan.ProjectMCP(data, "muse_unsupported_mcp_identity")
}

func ownsScanHook(command string) bool {
	_, owned := parseInvocation(command)
	return owned
}

type scanHandler struct {
	devconfig.ScanHook
	OnFailure *scanHandler `json:"onFailure"`
}

func scanHooks(data []byte) ([]systemscan.Projection, error) {
	var doc *struct {
		SchemaVersion *int `json:"schema_version"`
		devconfig.ScanHookConfig[scanHandler]
	}
	if json.Unmarshal(data, &doc) != nil || doc == nil ||
		(doc.SchemaVersion != nil && *doc.SchemaVersion != settingsSchemaVersion) {
		return nil, devconfig.ErrMalformedScanConfig
	}
	var projections []systemscan.Projection
	var malformed bool
	for _, event := range slices.Sorted(maps.Keys(doc.Hooks)) {
		for groupIndex, group := range doc.Hooks[event] {
			for hookIndex, h := range group.Hooks {
				selector := fmt.Sprintf("hooks[%q][%d].hooks[%d]", event, groupIndex, hookIndex)
				for handler := &h; handler != nil; handler = handler.OnFailure {
					switch {
					case handler.Type == "command" && handler.Command != "":
						projections = append(projections, systemscan.Projection{Kind: systemscan.HookCommand, Text: handler.Text(), Selector: selector})
					case handler.Type == "command":
						malformed = true
					default:
						projections = append(projections, systemscan.Projection{Kind: systemscan.HookCommand, Gap: "muse_non_command_hook"})
					}
					selector += ".onFailure"
				}
			}
		}
	}
	if malformed {
		return nil, devconfig.ErrMalformedScanConfig
	}
	return projections, nil
}
