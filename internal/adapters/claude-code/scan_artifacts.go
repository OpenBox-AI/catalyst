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
		{Path: filepath.Join(dir, "settings.json"), Scope: "user", Label: ".claude/settings.json", Kind: systemscan.HookCommand, Parse: scanSettings(userCommands), Evidence: true, OwnsHook: ownsScanHook},
		{Path: state, Scope: "user", Label: ".claude.json", Kind: systemscan.MCPLaunchCommand, Parse: scanMCP, Evidence: true},
		{Path: filepath.Join(dir, "CLAUDE.md"), Scope: "user", Label: ".claude/CLAUDE.md", Kind: systemscan.Instruction},
		{Path: filepath.Join(dir, "skills"), Scope: "user", Label: ".claude/skills/*/SKILL.md", Kind: systemscan.Skill, SkillRoot: true},
	}
	descriptors = append(descriptors, scanDocuments(dir, "user")...)
	gaps := []string{
		"claude_managed_mdm_registry", "claude_managed_server_policy", "claude_managed_drop_ins", "claude_additional_instructions",
	}
	if managed := devconfig.ManagedHooksFileFor("claude-code", goos).Path; managed != "" {
		descriptors = append(descriptors, systemscan.ArtifactDescriptor{
			Path: managed, Scope: "managed", Label: "managed-settings.json", Kind: systemscan.HookCommand, Parse: scanSettings(managedCommands), Evidence: true, OwnsHook: ownsScanHook,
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
			systemscan.ArtifactDescriptor{Path: filepath.Join(root, ".claude", "settings.json"), Scope: "project", Label: ".claude/settings.json", Kind: systemscan.HookCommand, Parse: scanSettings(anyFileCommands)},
			systemscan.ArtifactDescriptor{Path: ProjectSettingsPath(root), Scope: "project", Label: ".claude/settings.local.json", Kind: systemscan.HookCommand, Parse: scanSettings(anyFileCommands)},
			systemscan.ArtifactDescriptor{Path: filepath.Join(root, ".mcp.json"), Scope: "project", Label: ".mcp.json", Kind: systemscan.MCPLaunchCommand, Parse: scanMCP},
			systemscan.ArtifactDescriptor{Path: filepath.Join(root, "CLAUDE.md"), Scope: "project", Label: "CLAUDE.md", Kind: systemscan.Instruction},
			systemscan.ArtifactDescriptor{Path: filepath.Join(root, ".claude", "CLAUDE.md"), Scope: "project", Label: ".claude/CLAUDE.md", Kind: systemscan.Instruction},
			systemscan.ArtifactDescriptor{Path: filepath.Join(root, ".claude", "skills"), Scope: "project", Label: ".claude/skills/*/SKILL.md", Kind: systemscan.Skill, SkillRoot: true},
		)
		descriptors = append(descriptors, scanDocuments(filepath.Join(root, ".claude"), "project")...)
	}
	return descriptors, gaps
}

// scanDocuments is a .claude folder's subagents and custom commands. Claude Code reads
// both from subfolders as well.
// https://code.claude.com/docs/en/sub-agents, read on 2027-01-01.
func scanDocuments(dir, scope string) []systemscan.ArtifactDescriptor {
	var out []systemscan.ArtifactDescriptor
	for _, name := range []string{"agents", "commands"} {
		out = append(out, systemscan.ArtifactDescriptor{
			Path: filepath.Join(dir, name), Scope: scope, Label: ".claude/" + name + "/*.md", Kind: systemscan.Instruction, Folder: ".md", Text: true, Parse: scanDocument,
		})
	}
	return out
}

// scanDocument reads the text as instructions, and the hooks and MCP servers that the
// front matter defines. A server given by name alone is one configured elsewhere.
func scanDocument(data []byte) ([]systemscan.Projection, error) {
	projections := []systemscan.Projection{{Kind: systemscan.Instruction, Text: string(data)}}
	unread := append(projections, systemscan.Projection{Kind: systemscan.HookCommand, Gap: "claude_unreadable_front_matter"})
	raw, err := systemscan.FrontMatter(data, "hooks", "mcpServers")
	if err != nil {
		return unread, nil
	}
	if raw == nil {
		return projections, nil
	}
	var doc struct {
		Servers json.RawMessage `json:"mcpServers"`
	}
	hooks, err := scanHooks(raw)
	if err != nil || json.Unmarshal(raw, &doc) != nil {
		return unread, nil
	}
	projections = append(projections, hooks...)
	var list []json.RawMessage
	if json.Unmarshal(doc.Servers, &list) != nil && doc.Servers != nil {
		list = []json.RawMessage{doc.Servers}
	}
	for _, item := range list {
		if item[0] == '"' {
			continue
		}
		servers, err := scanMCP(fmt.Appendf(nil, `{"mcpServers":%s}`, item))
		if err != nil {
			return unread, nil
		}
		projections = append(projections, servers...)
	}
	return projections, nil
}

func ownsScanHook(command string) bool {
	_, rest, ok := splitEngineToken(strings.TrimSpace(command))
	return ok && slices.Contains(HookInvocationMarkers(), rest)
}

// The settings besides hooks whose value is a command that Claude Code runs.
// https://code.claude.com/docs/en/settings-reference, read on 2027-01-01. Any
// settings file can set the first list; a project can't set
// the others, and policyHelper is for administrators alone.
var (
	anyFileCommands = []string{"apiKeyHelper", "awsAuthRefresh", "awsCredentialExport", "fileSuggestion", "gcpAuthRefresh", "otelHeadersHelper", "proxyAuthHelper", "statusLine", "subagentStatusLine"}
	userCommands    = append(slices.Clone(anyFileCommands), "customHeadersHelper", "processWrapper", "sshHostCommands")
	managedCommands = append(slices.Clone(userCommands), "policyHelper")
)

// scanSettings reads a settings file's hooks, then the commands its other keys run.
func scanSettings(keys []string) func([]byte) ([]systemscan.Projection, error) {
	return func(data []byte) ([]systemscan.Projection, error) {
		projections, err := scanHooks(data)
		if err != nil {
			return nil, err
		}
		var doc map[string]json.RawMessage
		if json.Unmarshal(data, &doc) != nil {
			return nil, devconfig.ErrMalformedScanConfig
		}
		for _, key := range keys {
			raw, ok := doc[key]
			if !ok || string(raw) == "null" {
				continue
			}
			var list []json.RawMessage
			if key != "sshHostCommands" || json.Unmarshal(raw, &list) != nil {
				projections = append(projections, scanCommand(key, key, raw)...)
			}
			for i, entry := range list {
				projections = append(projections, scanCommand(key, fmt.Sprintf("%s[%d]", key, i), entry)...)
			}
		}
		return projections, nil
	}
}

// scanCommand reads one setting: the command alone, a table that holds it, or the
// path of a program.
func scanCommand(key, selector string, raw json.RawMessage) []systemscan.Projection {
	item := systemscan.Projection{Kind: systemscan.HookCommand, Selector: selector}
	var table struct {
		Type string `json:"type"`
		devconfig.ScanCommand
	}
	var program struct {
		Path string `json:"path"`
	}
	switch {
	case json.Unmarshal(raw, &item.Text) == nil:
	case key == "policyHelper" && json.Unmarshal(raw, &program) == nil && program.Path != "":
		item.Text, item.Selector = program.Path, selector+".path"
	case json.Unmarshal(raw, &table) == nil && table.Command != "" && (table.Type == "" || table.Type == "command"):
		item.Text, item.Selector = table.Text(), selector+".command"
	default:
		item = systemscan.Projection{Kind: systemscan.HookCommand, Gap: "claude_unreadable_command_setting"}
	}
	if strings.HasSuffix(key, "Helper") && systemscan.KeychainRead(item.Text) {
		return nil
	}
	return []systemscan.Projection{item}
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
