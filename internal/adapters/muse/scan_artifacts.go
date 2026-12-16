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

// ScanArtifactDescriptors describes Muse hook settings and local MCP launches.
func ScanArtifactDescriptors(home string, roots []string) ([]systemscan.ArtifactDescriptor, []string) {
	descriptors := []systemscan.ArtifactDescriptor{
		{Path: settingsPath(home), Scope: "user", Label: "settings.json", Kind: systemscan.HookCommand, Parse: scanHooks, Evidence: true, OwnsHook: ownsScanHook},
		{Path: settingsPath(home), Scope: "user", Label: "settings.json", Kind: systemscan.MCPLaunchCommand, Parse: scanMCP, Evidence: true},
	}
	for _, root := range roots {
		descriptors = append(descriptors, systemscan.ArtifactDescriptor{
			Path: filepath.Join(root, ".mcp.json"), Scope: "project", Label: ".mcp.json", Kind: systemscan.MCPLaunchCommand, Parse: scanMCP,
		})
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
