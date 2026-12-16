package constraints_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
)

const connectedTool = "mcp__test-tools__run_command"

func TestConnectedCommandUsesShellEffectsAndExactRules(t *testing.T) {
	cwd := t.TempDir()
	invocation := &constraints.MCPInvocation{Verified: true, Server: "test-tools", Operation: "run_command", ExecutionCWD: cwd}
	rule, err := celcheck.Compile(`command_matches("\\brm\\s+(-[a-zA-Z]*([rR][a-zA-Z]*f|f[a-zA-Z]*[rR])[a-zA-Z]*|-[rR]\\s+-f|-f\\s+-[rR])\\b") && !command_matches("^\\s*rm(\\s+-[a-zA-Z]+)+(\\s+(\\./)?([\\w.-]+/)*(node_modules|dist)/?)+\\s*$")`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		command string
		breaks  bool
		targets []string
	}{
		{"rm -rf migrations", true, []string{"migrations"}},
		{"rm -rf node_modules dist", false, []string{"node_modules", "dist"}},
		{"rm -rf dist migrations", true, []string{"dist", "migrations"}},
		// The historical text regex still matches quoted data. No file change
		// may be invented for it by the shell effect parser.
		{"printf '%s' 'rm -rf migrations'", true, nil},
	} {
		t.Run(tc.command, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.command})
			projected, err := constraints.ProjectMCPCommand(connectedTool, raw, invocation)
			if err != nil || projected == nil {
				t.Fatalf("projection failed %v", err)
			}
			changes := constraints.Normalise("Bash", projected, cwd, nil)
			if len(changes) != len(tc.targets) {
				t.Fatalf("changes %+v", changes)
			}
			for i, target := range tc.targets {
				if changes[i].Path != filepath.Join(cwd, target) || changes[i].Op != constraints.OpDelete {
					t.Fatalf("wrong change %+v", changes[i])
				}
			}
			in := checkinput.Build(checkinput.Params{Tool: "Bash", ToolInput: projected, RepoRoot: cwd, Changes: changes})
			result := rule.Eval(celcheck.Call{Input: in, Root: cwd, Changes: changes})
			if in.Action.Command != tc.command || result.Err != nil || result.Breaks != tc.breaks {
				t.Fatalf("command %q result %+v", in.Action.Command, result)
			}
		})
	}
}

func TestConnectedCommandRequiresVerifiedContract(t *testing.T) {
	cwd := t.TempDir()
	trusted := constraints.MCPInvocation{Verified: true, Server: "test-tools", Operation: "run_command", ExecutionCWD: cwd}
	raw := json.RawMessage(`{"command":"pwd"}`)
	for _, v := range []*constraints.MCPInvocation{nil, {Operation: "run_command"}, {Verified: true, Server: "test-tools", Operation: "read"}} {
		if got, err := constraints.ProjectMCPCommand(connectedTool, raw, v); got != nil || err != nil {
			t.Fatalf("unrelated projected: %s %v", got, err)
		}
	}
	for _, bad := range []string{`{}`, `{"command":[]}`, `{"command":null}`, `{"command":"pwd","command":"ls"}`, `{"Command":"pwd"}`, `{"command":"pwd","cwd":"."}`, `{"command":"pwd"}{}`, `{"command":" "}`, `{"command":"\u0000"}`, `{"command":"` + strings.Repeat("x", checkinput.MaxCommandBytes+1) + `"}`} {
		if got, err := constraints.ProjectMCPCommand(connectedTool, json.RawMessage(bad), &trusted); got != nil || err == nil {
			t.Errorf("accepted malformed command (%d bytes)", len(bad))
		}
	}
	for _, v := range []constraints.MCPInvocation{{Verified: true, Server: "test-tools", Operation: "run_command"}, {Verified: true, Server: "other", Operation: "run_command", ExecutionCWD: cwd}} {
		if got, err := constraints.ProjectMCPCommand(connectedTool, raw, &v); got != nil || err == nil {
			t.Errorf("invalid binding accepted %+v", v)
		}
	}
}
