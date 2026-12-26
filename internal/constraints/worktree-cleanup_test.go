package constraints

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestCleanupBackupProtection(t *testing.T) {
	root := Canonical(t.TempDir())
	linked := filepath.Join(root, "linked")
	if err := os.Mkdir(linked, 0700); err != nil {
		t.Fatal(err)
	}
	lookup := func(name string) (*WorktreeCleanup, []FileChange) {
		t.Helper()
		script := fmt.Sprintf(`set -e
worktree="$PWD"
main="%s"
cp source "$main/%s"
cd "$main"
git worktree remove "$worktree"`, filepath.ToSlash(root), name)
		input, err := json.Marshal(map[string]string{"cmd": script, "workdir": "linked"})
		if err != nil {
			t.Fatal(err)
		}
		effect := ClassifyCall("exec_command", input, root, nil, nil)
		return CleanupForRules("exec_command", input, root, effect.PolicyChanges()), effect.ProtectionChanges()
	}
	cleanup, changes := lookup("backup")
	dest := filepath.Join(root, "backup")
	if cleanup == nil || cleanup.Target != linked || cleanup.Directory != root || cleanup.Destination != dest {
		t.Fatalf("unexpected cleanup evidence: %+v", cleanup)
	}
	if len(changes) != 1 || changes[0].Path != dest || changes[0].CanonicalPath != dest || changes[0].Coverage != CoverageUnavailable {
		t.Fatalf("missing protection evidence or claimed coverage: %+v", changes)
	}
	if got, _ := lookup("linked"); got == nil || got.Target != "" {
		t.Fatalf("accepted directory destination: %+v", got)
	}
	if err := os.Symlink(dest, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got, _ := lookup("link"); got == nil || got.Target != "" {
		t.Fatalf("accepted redirected destination: %+v", got)
	}
}
