package hookflow

import (
	"encoding/json"
	"strings"
	"testing"
)

// The question names the folder of the held file, which can be in another
// checkout than the one the session runs in.
func TestHeldFolderNamesTheActionsFolder(t *testing.T) {
	const cwd = "/work/main"
	for _, tc := range []struct{ name, tool, input, want string }{
		{"edit in another checkout", "Edit", `{"file_path":"/work/other/src/App.tsx","old_string":"a","new_string":"b"}`, "/work/other/src"},
		{"relative write", "Write", `{"file_path":"src/App.tsx","content":"b"}`, "/work/main/src"},
		{"read", "Read", `{"file_path":"/work/other/README.md"}`, "/work/other"},
		{"patch over two folders", "apply_patch", `{"input":"*** Begin Patch\n*** Update File: src/a/x.go\n@@\n-a\n+b\n*** Update File: src/b/y.go\n@@\n-a\n+b\n*** End Patch"}`, "/work/main/src"},
		{"command", "Bash", `{"command":"ls"}`, cwd},
		{"tool without a file", "ToolSearch", `{"query":"x"}`, cwd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := PerCallInput{Tool: tc.tool, Cwd: cwd, Input: json.RawMessage(tc.input)}
			if got := heldFolder(in); got != tc.want {
				t.Fatalf("heldFolder = %q, want %q", got, tc.want)
			}
			if got := catalystChatSummary(in, CatalystActionEvaluation{describe: true, Reason: "Held."}); !strings.Contains(got, " in "+tc.want+". ") {
				t.Fatalf("summary = %q", got)
			}
		})
	}
	if got := heldFolder(PerCallInput{Tool: "ToolSearch", Input: json.RawMessage(`{}`)}); got != "" {
		t.Fatalf("no folder is known, got %q", got)
	}
}
