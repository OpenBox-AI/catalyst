package codex

import (
	"context"
	"os"
	"path/filepath"
	"time"

	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
)

// verifiedCodexWorktree is the narrow exception to Codex home exclusion.
// Resolve aliases of the home itself, but never let a redirected worktrees
// directory make a private location eligible for recording.
func verifiedCodexWorktree(cwd string) bool {
	home, err := filepath.EvalSymlinks(defaultCodexHome())
	if err != nil || !filepath.IsAbs(home) {
		return false
	}
	base := filepath.Join(home, "worktrees")
	info, err := os.Lstat(base)
	if err != nil || !info.IsDir() {
		return false
	}
	dir, err := filepath.EvalSymlinks(cwd)
	if err != nil || !belowWorktrees(base, dir) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	root, ok := (obgit.Git{Dir: dir}).LinkedWorktreeRoot(ctx)
	if !ok || !belowWorktrees(base, root) {
		return false
	}
	rel, err := filepath.Rel(root, dir)
	return err == nil && filepath.IsLocal(rel)
}

func belowWorktrees(base, path string) bool {
	rel, err := filepath.Rel(base, path)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}
