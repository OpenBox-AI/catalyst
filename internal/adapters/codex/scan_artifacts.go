package codex

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
	"github.com/pelletier/go-toml/v2"
)

// ScanArtifactDescriptors describes Codex's fixed user and known-project
// scan surfaces. Roots must already be canonicalized and capped.
func ScanArtifactDescriptors(home string, getenv func(string) string, roots []string) ([]systemscan.ArtifactDescriptor, []string) {
	dir := devconfig.CodexHome(home, getenv)
	descriptors := []systemscan.ArtifactDescriptor{
		{Path: filepath.Join(dir, "config.toml"), Scope: "user", Label: "config.toml", Kind: systemscan.MCPLaunchCommand, Parse: scanMCP, Evidence: true},
		{Path: filepath.Join(dir, "hooks.json"), Scope: "user", Label: "hooks.json", Kind: systemscan.HookCommand, Parse: scanHooks, Evidence: true, OwnsHook: ownsScanHook},
		{Path: filepath.Join(dir, "config.toml"), Scope: "user", Label: "config.toml", Kind: systemscan.HookCommand, Parse: scanInlineHooks, Evidence: true, OwnsHook: ownsScanHook},
		{Path: filepath.Join(dir, "AGENTS.md"), Scope: "user", Label: "AGENTS.md", Kind: systemscan.Instruction},
		{Path: filepath.Join(dir, "skills"), Scope: "user", Label: "skills/*/SKILL.md", Kind: systemscan.Skill, SkillRoot: true},
		{Path: filepath.Join(home, ".agents", "skills"), Scope: "user", Label: ".agents/skills/*/SKILL.md", Kind: systemscan.Skill, SkillRoot: true},
	}
	for _, root := range roots {
		// Codex loads a project's own settings once the person trusts the project.
		config := filepath.Join(root, ".codex", "config.toml")
		descriptors = append(descriptors,
			systemscan.ArtifactDescriptor{Path: config, Scope: "project", Label: ".codex/config.toml", Kind: systemscan.MCPLaunchCommand, Parse: scanMCP},
			systemscan.ArtifactDescriptor{Path: config, Scope: "project", Label: ".codex/config.toml", Kind: systemscan.HookCommand, Parse: scanInlineHooks},
			systemscan.ArtifactDescriptor{Path: filepath.Join(root, ".codex", "hooks.json"), Scope: "project", Label: ".codex/hooks.json", Kind: systemscan.HookCommand, Parse: scanHooks},
			systemscan.ArtifactDescriptor{Path: filepath.Join(root, "AGENTS.md"), Scope: "project", Label: "AGENTS.md", Kind: systemscan.Instruction},
			systemscan.ArtifactDescriptor{Path: filepath.Join(root, ".agents", "skills"), Scope: "project", Label: ".agents/skills/*/SKILL.md", Kind: systemscan.Skill, SkillRoot: true},
		)
	}
	gaps := []string{"codex_additional_instructions", "codex_additional_hooks"}
	if len(roots) > 0 {
		// Codex also reads .codex in the folders between the project and where it was started.
		gaps = append(gaps, "codex_nested_project_settings")
	}
	return descriptors, gaps
}

func ownsScanHook(command string) bool {
	_, rest, ok := stripEngineToken(strings.TrimSpace(command))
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
			// What Codex runs instead on Windows.
			if w := cmp.Or(h.CommandWindows, h.CommandWindowsAlias); w != "" {
				projections = append(projections, systemscan.Projection{Kind: systemscan.HookCommand, Text: w, Selector: h.Selector + ".commandWindows"})
			}
		case h.Type == "command":
			return nil, devconfig.ErrMalformedScanConfig
		default:
			projections = append(projections, systemscan.Projection{Kind: systemscan.HookCommand, Gap: "codex_non_command_hook"})
		}
	}
	return projections, nil
}

// scanInlineHooks reads the hooks in a config.toml: the events of hooks.json as tables, and
// hooks.state, which is Codex's own record of the ones the person trusted.
func scanInlineHooks(data []byte) ([]systemscan.Projection, error) {
	var doc struct {
		Hooks map[string]any `toml:"hooks" json:"hooks"`
	}
	if toml.Unmarshal(data, &doc) != nil {
		return nil, devconfig.ErrMalformedScanConfig
	}
	delete(doc.Hooks, "state")
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, devconfig.ErrMalformedScanConfig
	}
	return scanHooks(raw)
}

func scanMCP(data []byte) ([]systemscan.Projection, error) {
	var doc struct {
		Servers map[string]struct {
			URL         string `toml:"url"`
			Environment string `toml:"environment_id"`
			devconfig.ScanCommand
		} `toml:"mcp_servers"`
	}
	if toml.Unmarshal(data, &doc) != nil {
		return nil, devconfig.ErrMalformedScanConfig
	}
	var projections []systemscan.Projection
	for _, name := range slices.Sorted(maps.Keys(doc.Servers)) {
		s := doc.Servers[name]
		switch {
		case s.URL != "" || (s.Environment != "" && s.Environment != "local"):
			projections = append(projections, systemscan.Projection{Kind: systemscan.MCPLaunchCommand, Gap: "remote_mcp_identity"})
		case s.Command != "":
			projections = append(projections, systemscan.Projection{Kind: systemscan.MCPLaunchCommand, Text: s.Text(), Selector: fmt.Sprintf("mcp_servers[%q]", name)})
		default:
			projections = append(projections, systemscan.Projection{Kind: systemscan.MCPLaunchCommand, Gap: "codex_unsupported_mcp_identity"})
		}
	}
	return projections, nil
}
