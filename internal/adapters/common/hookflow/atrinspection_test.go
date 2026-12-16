package hookflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestATRInspectionNativeInputs(t *testing.T) {
	f := newPerCall(t)
	if err := os.WriteFile(filepath.Join(f.root, "notes.md"), []byte("Meeting notes."), 0600); err != nil {
		t.Fatal(err)
	}
	in := PerCallInput{Scope: f.scope, Cwd: f.root}
	for _, tc := range []struct{ provider, tool, input string }{
		{lms.Claude, "Read", `{"file_path":"notes.md","limit":20}`},
		{lms.Muse, "read_file", `{"path":"notes.md"}`},
		{lms.Codex, "exec_command", `{"cmd":"cat notes.md","max_output_tokens":100}`},
		{lms.Claude, "Bash", `{"command":"wc -l notes.md"}`},
		{lms.Muse, "shell", `{"command":"sed -n '1,3p' notes.md"}`},
	} {
		in.Scope.Provider, in.Tool, in.Input = tc.provider, tc.tool, json.RawMessage(tc.input)
		if atrInspectionBasis(t.Context(), in) == "" {
			t.Errorf("%s rejected %s", in.Scope.Provider, in.Input)
		}
	}
}

func TestATRInspectionRequiresPublicCheckoutFile(t *testing.T) {
	f := newPerCall(t)
	in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Read"}
	if err := os.WriteFile(filepath.Join(f.root, "notes.md"), []byte("gh"+"p_"+strings.Repeat("Zq9Lm2", 6)), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"notes.md", filepath.Join(t.TempDir(), "outside.md"), "elsewhere/../notes.md"} {
		in.Input, _ = json.Marshal(map[string]string{"file_path": path})
		if basis := atrInspectionBasis(t.Context(), in); basis != "" {
			t.Errorf("unverified file %q got a review basis", path)
		}
	}
}
