package constraints

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

type WorktreeCleanup = shellcmd.WorktreeCleanup

// CleanupForRules returns nil for ordinary commands. An empty cleanup means
// a linked removal was detected but its location could not be established.
func CleanupForRules(tool string, input json.RawMessage, cwd string, changes []FileChange) *WorktreeCleanup {
	if !isShellTool(tool) || !filepath.IsAbs(cwd) {
		return nil
	}
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return nil
	}
	script, ok := shellScript(in)
	if !ok || !strings.Contains(script, "worktree") {
		return nil
	}
	if tool == "bash" || tool == "exec_command" {
		cwd = shellCwd(in, cwd)
	}
	home, _ := os.UserHomeDir()
	p := shellcmd.Parse(script, cwd, home)
	if cleanup, ok := shellcmd.ResolveWorktreeCleanup(script, cwd, p); ok {
		if !cleanupMatches(cleanup, changes) {
			return &WorktreeCleanup{}
		}
		return &cleanup
	}
	for _, c := range p.Calls {
		if c.Name == "git" && c.Cwd == "" && len(c.Argv) >= 3 && c.Argv[1] == "worktree" && c.Argv[2] == "remove" {
			return &WorktreeCleanup{}
		}
	}
	return nil
}

func cleanupMatches(cleanup WorktreeCleanup, changes []FileChange) bool {
	if cleanup.Destination == "" {
		return len(changes) == 0
	}
	return len(changes) == 1 && changes[0].Op == OpWrite &&
		changes[0].Path == cleanup.Destination && changes[0].CanonicalPath == Canonical(cleanup.Destination) &&
		changes[0].OldPath == "" && changes[0].OldCanonicalPath == "" && backupFile(cleanup.Destination)
}

// A directory operand changes cp's destination. A link may redirect it
// elsewhere. Neither is evidence of a single known backup file.
func backupFile(path string) bool {
	info, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist) || err == nil && info.Mode().IsRegular()
}
