package hookflow

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git/worktree"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

var errUnknownCleanupLocation = errors.New("unknown cleanup location")
var errUnverifiedCleanup = errors.New("cannot verify the linked worktree, branch and repository for cleanup")

// Git can remove a linked checkout from another checkout. Keep path and branch
// checks relative to the removed checkout. Sharing a rule store never makes
// file edits to two different trees interchangeable.
func cleanupCheckout(session string, changes []constraints.FileChange, cleanup constraints.WorktreeCleanup) (string, bool) {
	if !filepath.IsAbs(cleanup.Target) || !filepath.IsAbs(cleanup.Directory) || !filepath.IsAbs(session) {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	discover := func(dir string) (worktree.Paths, bool) {
		return worktree.Discover(gitexec.CommandContext(ctx, "-C", dir))
	}
	target, ok := discover(cleanup.Target)
	if !ok || target.Root != constraints.Canonical(cleanup.Target) || !target.RegisteredLink() {
		return "", false
	}
	// A native tool may specify a workdir different from the session root.
	for _, dir := range []string{session, cleanup.Start, cleanup.Directory} {
		if !filepath.IsAbs(dir) {
			return "", false
		}
		root, err := sessionstate.CanonicalCheckout(dir)
		if err != nil {
			return "", false
		}
		if root == target.Root {
			continue
		}
		paths, ok := discover(dir)
		if !ok || paths.Root != root || paths.Common != target.Common {
			return "", false
		}
		main := paths.Admin == paths.Common && paths.Admin == filepath.Join(paths.Root, ".git")
		if !main && !paths.RegisteredLink() {
			return "", false
		}
	}
	if cleanup.Branch != "" {
		head, err := devconfig.ReadRegularNoFollow(filepath.Join(target.Admin, "HEAD"), 4096)
		if err != nil || strings.TrimSuffix(strings.TrimSuffix(string(head), "\n"), "\r") != "ref: refs/heads/"+cleanup.Branch {
			return "", false
		}
	}
	if root, placed := changedCheckout(changes); !placed || root != "" && root != target.Root {
		return "", false
	}
	return target.Root, true
}
