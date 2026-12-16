package claudecode

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
)

func TestScanClaudeLocalMCPUsesOnlyKnownProjects(t *testing.T) {
	roots := []string{"/known-z", "/known-a"}
	parse := scanLocalMCP(roots)
	roots[1] = "/excluded"
	raw := []byte(`{"projects":{"/known-z":{"mcpServers":{"b":{"command":"launch-z"}}},"/excluded":{"mcpServers":42},"/known-a":{"mcpServers":{"a":{"type":"stdio","command":"launch-a","args":["one","two"],"env":{"TOKEN":"private"}}}}}}`)
	got, err := parse(raw)
	want := []systemscan.Projection{
		{Kind: systemscan.MCPLaunchCommand, Text: "launch-a one two", Root: "/known-a", Selector: `projects["/known-a"].mcpServers["a"]`},
		{Kind: systemscan.MCPLaunchCommand, Text: "launch-z", Root: "/known-z", Selector: `projects["/known-z"].mcpServers["b"]`},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("local MCP projections = %+v, error = %v, want %+v", got, err, want)
	}
}

func TestScanClaudeHookEvidenceUsesExactInvocation(t *testing.T) {
	ds, _ := ScanArtifactDescriptors(t.TempDir(), nil, nil, "linux")
	for _, d := range ds {
		if d.Kind != systemscan.HookCommand {
			continue
		}
		t.Run(d.Scope, func(t *testing.T) {
			for _, tc := range []struct {
				command string
				owned   bool
			}{
				{`"/Applications/OpenBox Dev/bin/openbox" hook claude-code SessionStart`, true},
				{"openbox hook claude-code PreToolUse", true},
				{"echo && openbox hook claude-code PreToolUse", false},
				{"openbox hook claude-code UnknownEvent", false},
			} {
				data, err := json.Marshal(map[string]any{
					"hooks": map[string]any{"PreToolUse": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": tc.command}}}}},
				})
				if err != nil {
					t.Fatal(err)
				}
				projections, err := d.Parse(data)
				if err != nil || len(projections) != 1 || !d.Evidence || d.OwnsHook == nil ||
					d.OwnsHook(projections[0].Text) != tc.owned {
					t.Fatalf("incorrect evidence for %q: %v, %v", tc.command, projections, err)
				}
			}
		})
	}
}

func TestScanClaudeNonCommandHooksEmitCoverageGap(t *testing.T) {
	got, err := scanHooks([]byte(`{"hooks":{"PreToolUse":[{"hooks":[{"type":"http","url":"private"},{"type":"prompt","prompt":"private"}]}]}}`))
	want := []systemscan.Projection{
		{Kind: systemscan.HookCommand, Gap: "claude_non_command_hook"},
		{Kind: systemscan.HookCommand, Gap: "claude_non_command_hook"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("non-command hooks = %+v, error = %v, want %+v", got, err, want)
	}
}
