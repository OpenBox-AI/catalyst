package providers

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
)

func TestScanArtifactContractManifest(t *testing.T) {
	home := filepath.Join(t.TempDir(), "private-home")
	project := filepath.Join(t.TempDir(), "private-project")
	claudeOverride := filepath.Join(t.TempDir(), "private-claude")
	codexOverride := filepath.Join(t.TempDir(), "private-codex")
	env := func(key string) string {
		return map[string]string{"CLAUDE_CONFIG_DIR": claudeOverride, "CODEX_HOME": codexOverride}[key]
	}
	noEnv := func(string) string { return "" }

	type descriptor struct {
		path, scope, label         string
		kind                       systemscan.ArtifactKind
		parse, skillRoot, evidence bool
	}
	assertDescriptor := func(t *testing.T, got systemscan.ArtifactDescriptor, want descriptor) {
		t.Helper()
		actual := descriptor{got.Path, got.Scope, got.Label, got.Kind, got.Parse != nil, got.SkillRoot, got.Evidence}
		if actual != want {
			t.Fatalf("descriptor = %+v, want %+v", actual, want)
		}
		if (got.OwnsHook != nil) != (want.evidence && want.kind == systemscan.HookCommand) {
			t.Fatalf("unexpected hook evidence parser for %q", want.label)
		}
	}
	tests := []struct {
		id          string
		provider    provider.Name
		goos        string
		getenv      func(string) string
		descriptors []descriptor
		gaps        []string
	}{
		{
			id:       "claude-linux-default-user-and-project",
			provider: provider.ClaudeCode, goos: "linux", getenv: noEnv,
			descriptors: []descriptor{
				{filepath.Join(home, ".claude", "settings.json"), "user", ".claude/settings.json", systemscan.HookCommand, true, false, true},
				{filepath.Join(home, ".claude.json"), "user", ".claude.json", systemscan.MCPLaunchCommand, true, false, true},
				{filepath.Join(home, ".claude", "CLAUDE.md"), "user", ".claude/CLAUDE.md", systemscan.Instruction, false, false, false},
				{filepath.Join(home, ".claude", "skills"), "user", ".claude/skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(home, ".claude", "agents"), "user", ".claude/agents/*.md", systemscan.Instruction, true, false, false},
				{filepath.Join(home, ".claude", "commands"), "user", ".claude/commands/*.md", systemscan.Instruction, true, false, false},
				{"/etc/claude-code/managed-settings.json", "managed", "managed-settings.json", systemscan.HookCommand, true, false, true},
				{filepath.Join(home, ".claude.json"), "project", ".claude.json", systemscan.MCPLaunchCommand, true, false, false},
				{filepath.Join(project, ".claude", "settings.json"), "project", ".claude/settings.json", systemscan.HookCommand, true, false, false},
				{filepath.Join(project, ".claude", "settings.local.json"), "project", ".claude/settings.local.json", systemscan.HookCommand, true, false, false},
				{filepath.Join(project, ".mcp.json"), "project", ".mcp.json", systemscan.MCPLaunchCommand, true, false, false},
				{filepath.Join(project, "CLAUDE.md"), "project", "CLAUDE.md", systemscan.Instruction, false, false, false},
				{filepath.Join(project, ".claude", "CLAUDE.md"), "project", ".claude/CLAUDE.md", systemscan.Instruction, false, false, false},
				{filepath.Join(project, ".claude", "skills"), "project", ".claude/skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(project, ".claude", "agents"), "project", ".claude/agents/*.md", systemscan.Instruction, true, false, false},
				{filepath.Join(project, ".claude", "commands"), "project", ".claude/commands/*.md", systemscan.Instruction, true, false, false},
			},
			gaps: []string{"claude_managed_mdm_registry", "claude_managed_server_policy", "claude_managed_drop_ins", "claude_additional_instructions"},
		},
		{
			id:       "claude-darwin-override-and-managed",
			provider: provider.ClaudeCode, goos: "darwin", getenv: env,
			descriptors: []descriptor{
				{filepath.Join(claudeOverride, "settings.json"), "user", ".claude/settings.json", systemscan.HookCommand, true, false, true},
				{filepath.Join(claudeOverride, ".claude.json"), "user", ".claude.json", systemscan.MCPLaunchCommand, true, false, true},
				{filepath.Join(claudeOverride, "CLAUDE.md"), "user", ".claude/CLAUDE.md", systemscan.Instruction, false, false, false},
				{filepath.Join(claudeOverride, "skills"), "user", ".claude/skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(claudeOverride, "agents"), "user", ".claude/agents/*.md", systemscan.Instruction, true, false, false},
				{filepath.Join(claudeOverride, "commands"), "user", ".claude/commands/*.md", systemscan.Instruction, true, false, false},
				{"/Library/Application Support/ClaudeCode/managed-settings.json", "managed", "managed-settings.json", systemscan.HookCommand, true, false, true},
			},
			gaps: []string{"claude_managed_mdm_registry", "claude_managed_server_policy", "claude_managed_drop_ins", "claude_additional_instructions"},
		},
		{
			id:       "claude-windows-managed",
			provider: provider.ClaudeCode, goos: "windows", getenv: noEnv,
			descriptors: []descriptor{
				{filepath.Join(home, ".claude", "settings.json"), "user", ".claude/settings.json", systemscan.HookCommand, true, false, true},
				{filepath.Join(home, ".claude.json"), "user", ".claude.json", systemscan.MCPLaunchCommand, true, false, true},
				{filepath.Join(home, ".claude", "CLAUDE.md"), "user", ".claude/CLAUDE.md", systemscan.Instruction, false, false, false},
				{filepath.Join(home, ".claude", "skills"), "user", ".claude/skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(home, ".claude", "agents"), "user", ".claude/agents/*.md", systemscan.Instruction, true, false, false},
				{filepath.Join(home, ".claude", "commands"), "user", ".claude/commands/*.md", systemscan.Instruction, true, false, false},
				{`C:\Program Files\ClaudeCode\managed-settings.json`, "managed", "managed-settings.json", systemscan.HookCommand, true, false, true},
			},
			gaps: []string{"claude_managed_mdm_registry", "claude_managed_server_policy", "claude_managed_drop_ins", "claude_additional_instructions"},
		},
		{
			id:       "claude-unsupported-os",
			provider: provider.ClaudeCode, goos: "freebsd", getenv: noEnv,
			descriptors: []descriptor{
				{filepath.Join(home, ".claude", "settings.json"), "user", ".claude/settings.json", systemscan.HookCommand, true, false, true},
				{filepath.Join(home, ".claude.json"), "user", ".claude.json", systemscan.MCPLaunchCommand, true, false, true},
				{filepath.Join(home, ".claude", "CLAUDE.md"), "user", ".claude/CLAUDE.md", systemscan.Instruction, false, false, false},
				{filepath.Join(home, ".claude", "skills"), "user", ".claude/skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(home, ".claude", "agents"), "user", ".claude/agents/*.md", systemscan.Instruction, true, false, false},
				{filepath.Join(home, ".claude", "commands"), "user", ".claude/commands/*.md", systemscan.Instruction, true, false, false},
			},
			gaps: []string{"claude_managed_mdm_registry", "claude_managed_server_policy", "claude_managed_drop_ins", "claude_additional_instructions", "claude_managed_unsupported_os"},
		},
		{
			id:       "codex-home-override-and-project",
			provider: provider.Codex, goos: "darwin", getenv: env,
			descriptors: []descriptor{
				{filepath.Join(codexOverride, "config.toml"), "user", "config.toml", systemscan.MCPLaunchCommand, true, false, true},
				{filepath.Join(codexOverride, "hooks.json"), "user", "hooks.json", systemscan.HookCommand, true, false, true},
				{filepath.Join(codexOverride, "config.toml"), "user", "config.toml", systemscan.HookCommand, true, false, true},
				{filepath.Join(codexOverride, "AGENTS.md"), "user", "AGENTS.md", systemscan.Instruction, false, false, false},
				{filepath.Join(codexOverride, "skills"), "user", "skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(home, ".agents", "skills"), "user", ".agents/skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(codexOverride, "agents"), "user", "agents/*.toml", systemscan.Instruction, true, false, false},
				{filepath.Join(project, ".codex", "config.toml"), "project", ".codex/config.toml", systemscan.MCPLaunchCommand, true, false, false},
				{filepath.Join(project, ".codex", "config.toml"), "project", ".codex/config.toml", systemscan.HookCommand, true, false, false},
				{filepath.Join(project, ".codex", "hooks.json"), "project", ".codex/hooks.json", systemscan.HookCommand, true, false, false},
				{filepath.Join(project, "AGENTS.md"), "project", "AGENTS.md", systemscan.Instruction, false, false, false},
				{filepath.Join(project, ".agents", "skills"), "project", ".agents/skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(project, ".codex", "agents"), "project", ".codex/agents/*.toml", systemscan.Instruction, true, false, false},
			},
			gaps: []string{"codex_additional_instructions", "codex_additional_hooks", "codex_nested_project_settings"},
		},
		{
			id:       "codex-default-home",
			provider: provider.Codex, goos: "linux", getenv: noEnv,
			descriptors: []descriptor{
				{filepath.Join(home, ".codex", "config.toml"), "user", "config.toml", systemscan.MCPLaunchCommand, true, false, true},
				{filepath.Join(home, ".codex", "hooks.json"), "user", "hooks.json", systemscan.HookCommand, true, false, true},
				{filepath.Join(home, ".codex", "config.toml"), "user", "config.toml", systemscan.HookCommand, true, false, true},
				{filepath.Join(home, ".codex", "AGENTS.md"), "user", "AGENTS.md", systemscan.Instruction, false, false, false},
				{filepath.Join(home, ".codex", "skills"), "user", "skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(home, ".agents", "skills"), "user", ".agents/skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(home, ".codex", "agents"), "user", "agents/*.toml", systemscan.Instruction, true, false, false},
			},
			gaps: []string{"codex_additional_instructions", "codex_additional_hooks"},
		},
		{
			id:       "muse-settings-instructions-and-skills",
			provider: provider.Muse, goos: "darwin", getenv: env,
			descriptors: []descriptor{
				{filepath.Join(home, ".config", "muse", "settings.json"), "user", "settings.json", systemscan.HookCommand, true, false, true},
				{filepath.Join(home, ".config", "muse", "settings.json"), "user", "settings.json", systemscan.MCPLaunchCommand, true, false, true},
				{filepath.Join(home, ".config", "muse", "skills"), "user", "muse/skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(home, ".agents", "skills"), "user", ".agents/skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(home, ".claude", "skills"), "user", ".claude/skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(codexOverride, "skills"), "user", "skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(project, ".mcp.json"), "project", ".mcp.json", systemscan.MCPLaunchCommand, true, false, false},
				{filepath.Join(project, "AGENTS.md"), "project", "AGENTS.md", systemscan.Instruction, false, false, false},
				{filepath.Join(project, "CLAUDE.md"), "project", "CLAUDE.md", systemscan.Instruction, false, false, false},
				{filepath.Join(project, ".agents", "AGENTS.md"), "project", ".agents/AGENTS.md", systemscan.Instruction, false, false, false},
				{filepath.Join(project, ".claude", "CLAUDE.md"), "project", ".claude/CLAUDE.md", systemscan.Instruction, false, false, false},
				{filepath.Join(project, ".agents", "memory", "MEMORY.md"), "project", ".agents/memory/MEMORY.md", systemscan.Instruction, false, false, false},
				{filepath.Join(project, ".agents", "skills"), "project", ".agents/skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(project, ".claude", "skills"), "project", ".claude/skills/*/SKILL.md", systemscan.Skill, false, true, false},
				{filepath.Join(project, ".codex", "skills"), "project", ".codex/skills/*/SKILL.md", systemscan.Skill, false, true, false},
			},
			gaps: []string{"muse_instructions", "muse_skills"},
		},
		{id: "unknown-provider-with-private-value", provider: "private-provider"},
	}

	var ids []string
	for _, tc := range tests {
		ids = append(ids, tc.id)
	}
	wantIDs := []string{
		"claude-linux-default-user-and-project", "claude-darwin-override-and-managed",
		"claude-windows-managed", "claude-unsupported-os", "codex-home-override-and-project",
		"codex-default-home", "muse-settings-instructions-and-skills", "unknown-provider-with-private-value",
	}
	if !slices.Equal(ids, wantIDs) {
		t.Fatalf("artifact descriptor manifest = %v, want %v", ids, wantIDs)
	}
	for _, tc := range tests {
		t.Run(tc.id, func(t *testing.T) {
			var roots []string
			if strings.Contains(tc.id, "and-project") || tc.provider == provider.Muse {
				roots = []string{project}
			}
			got, gaps, err := ScanArtifacts(tc.provider, home, tc.getenv, roots, tc.goos)
			if tc.provider == "private-provider" {
				if !errors.Is(err, provider.ErrUnknown) || strings.Contains(err.Error(), "private-provider") {
					t.Fatalf("unknown provider = %v", err)
				}
				return
			}
			if tc.id == "claude-unsupported-os" && err == nil && !slices.Contains(gaps, "claude_managed_unsupported_os") {
				t.Errorf("devconfig.ManagedHooksFileFor(\"claude-code\", %q) names the Linux managed file "+
					"instead of no lane, so an unsupported system scans a managed file and reports no gap: "+
					"got %d descriptors, gaps %v", tc.goos, len(got), gaps)
			}
			if err != nil || len(got) != len(tc.descriptors) || !slices.Equal(gaps, tc.gaps) {
				t.Fatalf("got %d descriptors, gaps %v, err %v", len(got), gaps, err)
			}
			for i, d := range got {
				assertDescriptor(t, d, tc.descriptors[i])
			}
		})
	}
	checkScanProjectionManifest(t)
}

func checkScanProjectionManifest(t *testing.T) {
	tests := scanProjectionFixtures()
	want := []string{
		"claude-hook-command-args-excludes-other-fields",
		"claude-managed-hook-command", "claude-project-hook-command", "claude-local-hook-command",
		"claude-user-mcp-args-remote-and-exclusions", "claude-known-project-local-mcp", "claude-project-mcp",
		"codex-mcp-args-remote-and-exclusions", "codex-hook-command-args-excludes-other-fields",
		"codex-project-mcp", "codex-project-hook-command", "codex-user-inline-hooks", "codex-malformed-inline-hooks",
		"muse-handler-args-successor-and-exclusions", "muse-malformed-private-schema",
		"claude-malformed-private-server-name", "codex-malformed-private-server-name",
	}
	var ids []string
	for _, tc := range tests {
		ids = append(ids, tc.id)
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("artifact projection manifest = %v, want %v", ids, want)
	}
	project := filepath.Join(t.TempDir(), "private-project")
	for _, tc := range tests {
		t.Run(tc.id, func(t *testing.T) {
			ds, _, err := ScanArtifacts(tc.provider, t.TempDir(), nil, []string{project}, "linux")
			if err != nil {
				t.Fatal(err)
			}
			var parse func([]byte) ([]systemscan.Projection, error)
			for _, d := range ds {
				if d.Scope == tc.scope && d.Label == tc.label && (!strings.Contains(tc.id, "inline-hooks") || d.Kind == systemscan.HookCommand) {
					parse = d.Parse
					break
				}
			}
			if parse == nil {
				t.Fatal("no matching parser")
			}
			raw := strings.ReplaceAll(tc.raw, "\"KNOWN_ROOT\"", strconv.Quote(project))
			got, err := parse([]byte(raw))
			if tc.malformed {
				if err == nil || strings.Contains(err.Error(), "PRIVATE_") || len(got) != 0 {
					t.Fatalf("malformed input returned unsafe or missing error: %v, %v", got, err)
				}
				return
			}
			if tc.id == "claude-known-project-local-mcp" {
				tc.want[0].Root = project
				tc.want[0].Selector = "projects[" + strconv.Quote(project) + "]." + tc.want[0].Selector
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("projections = %+v, error = %v, want %+v", got, err, tc.want)
			}
			for _, p := range got {
				if strings.Contains(p.Gap, "PRIVATE_") {
					t.Fatalf("coverage gap contains a private value: %q", p.Gap)
				}
			}
		})
	}
}

type scanProjectionFixture struct {
	id                string
	provider          provider.Name
	scope, label, raw string
	want              []systemscan.Projection
	malformed         bool
}

func scanProjectionFixtures() []scanProjectionFixture {
	hook := func(text, selector string) systemscan.Projection {
		return systemscan.Projection{Kind: systemscan.HookCommand, Text: text, Selector: selector}
	}
	mcp := func(text, selector string) systemscan.Projection {
		return systemscan.Projection{Kind: systemscan.MCPLaunchCommand, Text: text, Selector: selector}
	}
	remote := systemscan.Projection{Kind: systemscan.MCPLaunchCommand, Gap: "remote_mcp_identity"}
	const hookJSON = `{"env":{"token":"PRIVATE_ENV"},"hooks":{"Z":[{"hooks":[{"type":"command","command":"PRIVATE_Z"}]}],"A":[{"matcher":"PRIVATE_MATCHER","hooks":[{"type":"command","command":"PRIVATE_COMMAND","args":["PRIVATE_ARG"],"cwd":"PRIVATE_CWD","env":{"token":"PRIVATE_HOOK_ENV"},"statusMessage":"PRIVATE_MESSAGE"}]}]},"shellOutput":"PRIVATE_OUTPUT"}`
	const mcpJSON = `{"mcpServers":{"PRIVATE_Z_REMOTE":{"type":"http","url":"PRIVATE_URL","headers":{"Authorization":"PRIVATE_HEADER"}},"PRIVATE_A_LOCAL":{"command":"PRIVATE_LAUNCH","args":["PRIVATE_LAUNCH_ARG"],"env":{"token":"PRIVATE_ENV"},"cwd":"PRIVATE_CWD"}},"oauthAccount":{"token":"PRIVATE_ACCOUNT"},"projects":{"KNOWN_ROOT":{"mcpServers":{"PRIVATE_SERVER_NAME":{"command":"PRIVATE_PROJECT_COMMAND"}},"history":["PRIVATE_HISTORY"]},"private-unknown-root":{"mcpServers":123}}}`
	const inlineHooks = `
[[hooks.PreToolUse]]
matcher = "PRIVATE_MATCHER"
[[hooks.PreToolUse.hooks]]
type = "command"
command = "PRIVATE_COMMAND"
command_windows = "PRIVATE_WINDOWS"
[hooks.state."PRIVATE_KEY"]
trusted_hash = "PRIVATE_HASH"
`
	return []scanProjectionFixture{
		{"claude-hook-command-args-excludes-other-fields", provider.ClaudeCode, "user", ".claude/settings.json", hookJSON, []systemscan.Projection{hook("PRIVATE_COMMAND PRIVATE_ARG", `hooks["A"][0].hooks[0]`), hook("PRIVATE_Z", `hooks["Z"][0].hooks[0]`)}, false},
		{"claude-managed-hook-command", provider.ClaudeCode, "managed", "managed-settings.json", hookJSON, []systemscan.Projection{hook("PRIVATE_COMMAND PRIVATE_ARG", `hooks["A"][0].hooks[0]`), hook("PRIVATE_Z", `hooks["Z"][0].hooks[0]`)}, false},
		{"claude-project-hook-command", provider.ClaudeCode, "project", ".claude/settings.json", hookJSON, []systemscan.Projection{hook("PRIVATE_COMMAND PRIVATE_ARG", `hooks["A"][0].hooks[0]`), hook("PRIVATE_Z", `hooks["Z"][0].hooks[0]`)}, false},
		{"claude-local-hook-command", provider.ClaudeCode, "project", ".claude/settings.local.json", hookJSON, []systemscan.Projection{hook("PRIVATE_COMMAND PRIVATE_ARG", `hooks["A"][0].hooks[0]`), hook("PRIVATE_Z", `hooks["Z"][0].hooks[0]`)}, false},
		{"claude-user-mcp-args-remote-and-exclusions", provider.ClaudeCode, "user", ".claude.json", mcpJSON, []systemscan.Projection{mcp("PRIVATE_LAUNCH PRIVATE_LAUNCH_ARG", `mcpServers["PRIVATE_A_LOCAL"]`), remote}, false},
		{"claude-known-project-local-mcp", provider.ClaudeCode, "project", ".claude.json", mcpJSON, []systemscan.Projection{mcp("PRIVATE_PROJECT_COMMAND", `mcpServers["PRIVATE_SERVER_NAME"]`)}, false},
		{"claude-project-mcp", provider.ClaudeCode, "project", ".mcp.json", mcpJSON, []systemscan.Projection{mcp("PRIVATE_LAUNCH PRIVATE_LAUNCH_ARG", `mcpServers["PRIVATE_A_LOCAL"]`), remote}, false},
		{"codex-mcp-args-remote-and-exclusions", provider.Codex, "user", "config.toml", `
[mcp_servers.PRIVATE_Z_REMOTE]
url = "PRIVATE_URL"
bearer_token_env_var = "PRIVATE_TOKEN"
http_headers = { Authorization = "PRIVATE_HEADER" }
[mcp_servers.PRIVATE_A_LOCAL]
command = "PRIVATE_LAUNCH"
args = ["PRIVATE_LAUNCH_ARG"]
cwd = "PRIVATE_CWD"
env = { token = "PRIVATE_ENV" }
[unrelated]
command = "PRIVATE_OTHER_COMMAND"
`, []systemscan.Projection{mcp("PRIVATE_LAUNCH PRIVATE_LAUNCH_ARG", `mcp_servers["PRIVATE_A_LOCAL"]`), remote}, false},
		{"codex-hook-command-args-excludes-other-fields", provider.Codex, "user", "hooks.json", hookJSON, []systemscan.Projection{hook("PRIVATE_COMMAND PRIVATE_ARG", `hooks["A"][0].hooks[0]`), hook("PRIVATE_Z", `hooks["Z"][0].hooks[0]`)}, false},
		{"codex-project-mcp", provider.Codex, "project", ".codex/config.toml", "[mcp_servers.a]\ncommand = \"PRIVATE_LAUNCH\"", []systemscan.Projection{mcp("PRIVATE_LAUNCH", `mcp_servers["a"]`)}, false},
		{"codex-project-hook-command", provider.Codex, "project", ".codex/hooks.json", hookJSON, []systemscan.Projection{hook("PRIVATE_COMMAND PRIVATE_ARG", `hooks["A"][0].hooks[0]`), hook("PRIVATE_Z", `hooks["Z"][0].hooks[0]`)}, false},
		{"codex-user-inline-hooks", provider.Codex, "user", "config.toml", inlineHooks, []systemscan.Projection{hook("PRIVATE_COMMAND", `hooks["PreToolUse"][0].hooks[0]`), hook("PRIVATE_WINDOWS", `hooks["PreToolUse"][0].hooks[0].commandWindows`)}, false},
		{"codex-malformed-inline-hooks", provider.Codex, "project", ".codex/config.toml", "[hooks]\nPreToolUse = \"PRIVATE_\"", nil, true},
		{"muse-handler-args-successor-and-exclusions", provider.Muse, "user", "settings.json", `{"schema_version":1,"telemetry":{"token":"PRIVATE_TELEMETRY"},"hooks":{"Z":[{"hooks":[{"type":"command","command":"PRIVATE_Z"}]}],"A":[{"matcher":"PRIVATE_MATCHER","hooks":[{"type":"command","command":"PRIVATE_COMMAND","args":["PRIVATE_ARG"],"env":{"token":"PRIVATE_HOOK_ENV"},"onFailure":{"type":"command","command":"PRIVATE_SUCCESSOR","args":["PRIVATE_SUCCESSOR_ARG"]}}]}]}}`, []systemscan.Projection{hook("PRIVATE_COMMAND PRIVATE_ARG", `hooks["A"][0].hooks[0]`), hook("PRIVATE_SUCCESSOR PRIVATE_SUCCESSOR_ARG", `hooks["A"][0].hooks[0].onFailure`), hook("PRIVATE_Z", `hooks["Z"][0].hooks[0]`)}, false},
		{"muse-malformed-private-schema", provider.Muse, "user", "settings.json", `{"schema_version":"PRIVATE_SCHEMA"}`, nil, true},
		{"claude-malformed-private-server-name", provider.ClaudeCode, "user", ".claude.json", `{"mcpServers":{"PRIVATE_SERVER":{"command":[]}}}`, nil, true},
		{"codex-malformed-private-server-name", provider.Codex, "user", "config.toml", "[mcp_servers.PRIVATE_SERVER]\ncommand = 42", nil, true},
	}
}
