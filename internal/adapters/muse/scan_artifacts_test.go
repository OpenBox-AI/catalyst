package muse

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
)

func TestScanMuseSettingsEvidenceUsesExactInvocation(t *testing.T) {
	ds, _ := ScanArtifactDescriptors(t.TempDir(), nil)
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
	descriptors, gaps := ScanArtifactDescriptors(t.TempDir(), []string{root})
	if len(descriptors) != 3 || descriptors[1].Kind != systemscan.MCPLaunchCommand ||
		descriptors[2].Path != filepath.Join(root, ".mcp.json") ||
		!reflect.DeepEqual(gaps, []string{"muse_instructions", "muse_skills"}) {
		t.Fatalf("scan descriptors or coverage gaps are incorrect")
	}
	for _, d := range descriptors[1:] {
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
