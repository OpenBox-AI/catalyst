package muse

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
)

func TestScanMuseSettingsEvidenceUsesExactInvocation(t *testing.T) {
	ds, _ := ScanArtifactDescriptors(t.TempDir(), nil, nil)
	settings := ds[0]
	if !settings.Evidence || settings.OwnsHook == nil {
		t.Fatal("settings are missing eligibility checks")
	}
	for _, tc := range []struct {
		command string
		owned   bool
	}{
		{`"/Applications/OpenBox Dev/bin/openbox" hook muse SessionStart`, true},
		{"openbox hook muse PreToolUse", true},
		{"openbox hook muse --fail-closed PreToolUse", true},
		{"echo && openbox hook muse PreToolUse", false},
		{"openbox hook muse UnknownEvent", false},
	} {
		if got := settings.OwnsHook(tc.command); got != tc.owned {
			t.Errorf("owns hook %q = %t, want %t", tc.command, got, tc.owned)
		}
	}
}

func TestScanMuseMissingSchemaVersionAndUnknownHandler(t *testing.T) {
	got, err := scanHooks([]byte(`{"hooks":{"PreToolUse":[{"hooks":[{"type":"future","command":"private"}]}]}}`))
	want := []systemscan.Projection{{Kind: systemscan.HookCommand, Gap: "muse_non_command_hook"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("unknown handler = %+v, error = %v, want %+v", got, err, want)
	}
}

func TestScanMuseLocatesFallbackHandlers(t *testing.T) {
	got, err := scanHooks([]byte(`{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"first","onFailure":{"type":"command","command":"fallback"}},{"type":"command","command":"second"}]}]}}`))
	if err != nil || len(got) != 3 {
		t.Fatalf("projections = %+v, error = %v", got, err)
	}
	want := []string{`hooks["PreToolUse"][0].hooks[0]`, `hooks["PreToolUse"][0].hooks[0].onFailure`, `hooks["PreToolUse"][0].hooks[1]`}
	for i, projection := range got {
		if projection.Selector != want[i] {
			t.Errorf("selector = %q, want %q", projection.Selector, want[i])
		}
	}
}

func TestScanMuseMCPSettingsProjectOnlyLaunchCommands(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	all, gaps := ScanArtifactDescriptors(home, nil, []string{root})
	var descriptors []systemscan.ArtifactDescriptor
	for _, d := range all {
		if d.Kind == systemscan.MCPLaunchCommand {
			descriptors = append(descriptors, d)
		}
	}
	if len(descriptors) != 2 || descriptors[0].Path != settingsPath(home) || descriptors[1].Path != filepath.Join(root, ".mcp.json") ||
		!reflect.DeepEqual(gaps, []string{"muse_instructions", "muse_skills"}) {
		t.Fatalf("scan descriptors or coverage gaps are incorrect")
	}
	for _, d := range descriptors {
		p, err := d.Parse([]byte(`{"mcpServers":{
			"local":{"type":"stdio","command":"echo","args":["example"],"env":{"EXAMPLE":"hidden"}},
			"remote":{"type":"http","url":"https://example.test","headers":{"X-Example":"hidden"}}
		}}`))
		want := []systemscan.Projection{
			{Kind: systemscan.MCPLaunchCommand, Text: "echo example", Selector: `mcpServers["local"]`},
			{Kind: systemscan.MCPLaunchCommand, Gap: "remote_mcp_identity"},
		}
		if err != nil || !reflect.DeepEqual(p, want) {
			t.Fatalf("projections = %+v, error = %v", p, err)
		}
	}
}

func TestScanMuseInstructionAndSkillLocations(t *testing.T) {
	home, root, xdg := t.TempDir(), t.TempDir(), t.TempDir()
	env := map[string]string{}
	paths := func() map[string]systemscan.ArtifactDescriptor {
		ds, _ := ScanArtifactDescriptors(home, func(k string) string { return env[k] }, []string{root})
		found := map[string]systemscan.ArtifactDescriptor{}
		for _, d := range ds {
			if d.Kind == systemscan.Instruction || d.Kind == systemscan.Skill {
				found[d.Path] = d
			}
		}
		return found
	}
	found := paths()
	for _, file := range []string{"AGENTS.md", "CLAUDE.md", ".agents/AGENTS.md", ".claude/CLAUDE.md", ".agents/memory/MEMORY.md"} {
		if d := found[filepath.Join(root, filepath.FromSlash(file))]; d.Kind != systemscan.Instruction || d.Label != file {
			t.Errorf("%s = %+v", file, d)
		}
	}
	for _, dir := range []string{".agents", ".claude", ".codex"} {
		if d := found[filepath.Join(root, dir, "skills")]; !d.SkillRoot || d.Shared {
			t.Errorf("project %s skills = %+v", dir, d)
		}
		// Other agents use these folders too, so they do not show that Muse is here.
		if d := found[filepath.Join(home, dir, "skills")]; !d.SkillRoot || !d.Shared || d.Evidence {
			t.Errorf("user %s skills = %+v", dir, d)
		}
	}
	if d := found[filepath.Join(home, ".config", "muse", "skills")]; !d.SkillRoot || d.Shared {
		t.Errorf("Muse's own skills = %+v", d)
	}
	env["XDG_CONFIG_HOME"], env["CODEX_HOME"] = xdg, filepath.Join(xdg, "codex")
	found = paths()
	if !found[filepath.Join(home, ".config", "muse", "skills")].SkillRoot {
		t.Error("the default folder is not read once XDG_CONFIG_HOME is set, though Muse falls back to it")
	}
	if !found[filepath.Join(xdg, "muse", "skills")].SkillRoot || !found[filepath.Join(xdg, "codex", "skills")].SkillRoot {
		t.Error("moved configuration folders are not followed")
	}
	env["XDG_CONFIG_HOME"] = "relative"
	if !paths()[filepath.Join(home, ".config", "muse", "skills")].SkillRoot {
		t.Error("a relative XDG_CONFIG_HOME is not ignored")
	}
}
