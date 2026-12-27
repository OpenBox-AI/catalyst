package constraints

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// FuzzNormalise feeds adversarial agent input through the gate-path parsers
// (the shell lexer, apply_patch and unified diffs, the self-ack guard): none
// may panic. The reader is fixed, so a fuzzed path never touches the disk.
func FuzzNormalise(f *testing.F) {
	for _, seed := range []struct{ tool, body string }{
		{"Bash", "echo hi > p; rm -rf src"},
		{"Bash", "cat <<'EOF' > a.ts\nexport const x = 1\nEOF\n"},
		{"Bash", "git apply x.patch && cp -r a b && mv c d"},
		{"Bash", "sed -i '' s/a/b/ \"$HOME/.openbox/x\" | tee >(cat) 2>&1"},
		{"apply_patch", "*** Begin Patch\n*** Update File: a.ts\n@@\n-a\n+b\n*** Move to: b.ts\n*** End Patch\n"},
		{"apply_patch", "*** Begin Patch\n*** Add File: a.ts\n+b\n\t*** Update File: b.ts\n@@\n *** End Patch\n *** End Patch\n"},
		{"apply_patch", "--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+b\n"},
		{"Write", "{}"},
	} {
		f.Add(seed.tool, seed.body)
	}
	read := func(string) ([]byte, error) { return []byte("line one\nline two\n"), nil }
	home := filepath.Join(f.TempDir(), ".openbox")
	f.Fuzz(func(t *testing.T, tool, body string) {
		var input json.RawMessage
		switch tool {
		case "apply_patch":
			input, _ = json.Marshal(map[string]string{"input": body})
		case "Write":
			input, _ = json.Marshal(map[string]string{"file_path": "/w/" + body, "content": body})
		case "Edit":
			input, _ = json.Marshal(map[string]string{"file_path": "/w/a", "old_string": body, "new_string": body + "x"})
		default:
			tool = "Bash"
			input, _ = json.Marshal(map[string]string{"command": body})
		}
		_ = Normalise(tool, input, "/w", read)
		_, _ = SelfAckViolation(tool, input, "", home)
	})
}
