package checkinput

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

var update = flag.Bool("update", false, "rewrite the golden inputs")

const root = "/work/repo"

func golden(t *testing.T, name string, in Input) {
	t.Helper()
	got, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("testdata", name+".json")
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if string(got) != string(want) {
		t.Fatalf("%s differs:\n got %s\nwant %s", name, got, want)
	}
}

func readNothing(string) ([]byte, error) { return nil, os.ErrNotExist }

func raw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func build(tool string, input json.RawMessage) Input {
	return Build(Params{
		Tool: tool, ToolInput: input, RepoRoot: root,
		Changes: constraints.Normalise(tool, input, root, readNothing),
		Session: Session{
			History:   []Call{{Tool: "Read", Kind: KindRead, Target: "docs/ticket.md"}},
			TicketKey: "DEMO-12", TicketsRead: []string{"DEMO-12"}, FirstChange: true, Goal: "Add a users endpoint",
		},
	})
}

func TestGoldenInputs(t *testing.T) {
	cases := map[string]Input{
		"edit":  build("Edit", raw(map[string]any{"file_path": root + "/src/api/users.ts", "old_string": "a()", "new_string": "b()"})),
		"write": build("Write", raw(map[string]any{"file_path": root + "/src/api/new.ts", "content": "export const x = 1\nexport const y = 2"})),
		"multiedit": build("MultiEdit", raw(map[string]any{"file_path": root + "/web/app.tsx", "edits": []any{
			map[string]any{"old_string": "red", "new_string": "#ff0000"}, map[string]any{"old_string": "x", "new_string": "y"}}})),
		"bash":        build("Bash", raw(map[string]any{"command": "npm install left-pad"})),
		"read":        build("Read", raw(map[string]any{"file_path": root + "/README.md"})),
		"apply_patch": build("apply_patch", raw(map[string]any{"command": "*** Begin Patch\n*** Update File: go.mod\n@@\n-go 1.26\n+go 1.27\n*** End Patch\n"})),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) { golden(t, name, in) })
	}
}

func TestKinds(t *testing.T) {
	cases := map[string]string{
		"Edit": KindChange, "Write": KindChange, "MultiEdit": KindChange, "NotebookEdit": KindChange,
		"apply_patch": KindChange, "Bash": KindCommand, "Read": KindRead, "NotebookRead": KindRead,
		"Grep": KindSearch, "Glob": KindSearch, "LS": KindSearch, "WebFetch": KindFetch, "WebSearch": KindFetch,
		"mcp__fs__write_file": KindChange, "mcp__fs__read_file": KindRead, "Task": KindRead,
		"bash": KindCommand, "write_file": KindChange, "edit_file": KindChange, "read_file": KindRead,
	}
	for tool, want := range cases {
		hasChanges := want == KindChange
		if got := Kind(tool, hasChanges); got != want {
			t.Errorf("Kind(%s) = %s, want %s", tool, got, want)
		}
	}
}

func TestOutsideAndUnknownPaths(t *testing.T) {
	in := Build(Params{Tool: "Write", RepoRoot: root, Changes: []constraints.FileChange{
		{Path: "/etc/hosts", Op: constraints.OpWrite, Coverage: constraints.CoverageFull},
		{Op: constraints.OpWrite, Coverage: constraints.CoverageUnavailable},
	}})
	if in.Action.Changes[0].Path != "/etc/hosts" || in.Action.Changes[1].Path != "" || in.Action.Changes[1].Coverage != constraints.CoverageUnavailable {
		t.Fatalf("changes = %+v", in.Action.Changes)
	}
}

func TestHistoryAndBodiesAreBounded(t *testing.T) {
	hist := make([]Call, MaxHistory+50)
	for i := range hist {
		hist[i] = Call{Tool: "Read", Kind: KindRead, Target: "f"}
	}
	hist[len(hist)-1].Target = "last"
	long := strings.Repeat("x", MaxCommandBytes+10)
	in := Build(Params{Tool: "Bash", ToolInput: raw(map[string]any{"command": long}), RepoRoot: root, Session: Session{History: hist}})
	if len(in.Session.History) != MaxHistory || in.Session.History[MaxHistory-1].Target != "last" {
		t.Fatalf("history = %d", len(in.Session.History))
	}
	if len(in.Action.Command) > MaxCommandBytes {
		t.Fatalf("command = %d bytes", len(in.Action.Command))
	}
}

func TestNativeCommandEvidence(t *testing.T) {
	for _, tc := range []struct{ tool, input, want string }{
		{"exec_command", `{"cmd":"go version"}`, "go version"},
		{"exec_command", `{"cmd":"go env GOOS","command":"go version"}`, "go env GOOS"},
		{"exec_command", `{"command":"go version"}`, "go version"},
		{"exec_command", `{"cmd":null,"command":"go version"}`, ""},
		{"Bash", `{"cmd":"go version","command":"go env GOOS"}`, "go env GOOS"},
		{"PowerShell", `{"command":"git status --short"}`, "git status --short"},
		{"pwsh", `{"command":"git push"}`, "git push"},
	} {
		a := build(tc.tool, json.RawMessage(tc.input)).Action
		if a.Command != tc.want || a.Target != tc.want {
			t.Errorf("%s %s: command %q, target %q, want %q", tc.tool, tc.input, a.Command, a.Target, tc.want)
		}
	}
}

func TestKindReadsEveryShellToolAsACommand(t *testing.T) {
	for _, tool := range []string{"Bash", "bash", "shell", "exec_command", "PowerShell"} {
		if got := Kind(tool, true); got != KindCommand {
			t.Errorf("Kind(%s) = %s", tool, got)
		}
	}
	if got := Kind("local_shell", true); got != KindChange {
		t.Errorf("Kind(local_shell) = %s", got)
	}
}
