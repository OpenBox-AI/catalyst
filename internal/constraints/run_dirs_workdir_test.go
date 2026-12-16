package constraints

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
)

func TestRunDirsCodexExplicitWorkdir(t *testing.T) {
	cwd := t.TempDir()
	root := filepath.Join(cwd, "nested")
	for _, tool := range []string{"exec_command", "bash"} {
		got, ok := RunDirs(tool, json.RawMessage(`{"cmd":"pwd","workdir":"nested"}`), cwd)
		if !ok || !slices.Equal(got, []string{root}) {
			t.Fatalf("%s: directories %v, ok=%v", tool, got, ok)
		}
	}
}
