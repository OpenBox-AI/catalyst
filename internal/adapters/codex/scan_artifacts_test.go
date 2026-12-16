package codex

import (
	"reflect"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
)

func TestScanCodexDoesNotProjectRemoteLaunchCommand(t *testing.T) {
	got, err := scanMCP([]byte(`
[mcp_servers.private-name]
command = "private-command"
args = ["private-args"]
environment_id = "private-executor"
`))
	want := []systemscan.Projection{{Kind: systemscan.MCPLaunchCommand, Gap: "remote_mcp_identity"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("remote MCP projection = %+v, error = %v, want %+v", got, err, want)
	}
}

func TestScanCodexLocatesNamedServer(t *testing.T) {
	got, err := scanMCP([]byte("[mcp_servers.\"local.server\"]\ncommand = \"tool-server\"\n"))
	if err != nil || len(got) != 1 || got[0].Selector != `mcp_servers["local.server"]` {
		t.Fatalf("server location = %+v, error = %v", got, err)
	}
}

func TestScanCodexHookEvidenceUsesExactInvocation(t *testing.T) {
	ds, _ := ScanArtifactDescriptors(t.TempDir(), nil, nil)
	hooks := ds[1]
	if !hooks.Evidence || hooks.OwnsHook == nil {
		t.Fatal("hooks are missing eligibility checks")
	}
	for _, tc := range []struct {
		command string
		owned   bool
	}{
		{`"/Applications/OpenBox Dev/bin/openbox" hook codex SessionStart`, true},
		{"openbox hook codex PreToolUse", true},
		{"echo && openbox hook codex PreToolUse", false},
		{"openbox hook codex UnknownEvent", false},
	} {
		if got := hooks.OwnsHook(tc.command); got != tc.owned {
			t.Errorf("owns hook %q = %t, want %t", tc.command, got, tc.owned)
		}
	}
}
