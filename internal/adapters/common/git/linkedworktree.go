package git

import (
	"context"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git/worktree"
)

// LinkedWorktreeRoot verifies the repository Git discovers from Dir against
// the checkout registered in its common directory. A copied .git file alone
// still passes rev-parse, but the registration points to the original checkout.
func (g Git) LinkedWorktreeRoot(ctx context.Context) (string, bool) {
	paths, ok := worktree.Discover(g.commandContext(ctx, nil))
	if !ok || !paths.RegisteredLink() {
		return "", false
	}
	return paths.Root, true
}

// MainWorktreeRoot returns the original checkout only for a verified linked
// worktree. A bare repository has no main checkout to display.
func (g Git) MainWorktreeRoot(ctx context.Context) (string, bool) {
	paths, ok := worktree.Discover(g.commandContext(ctx, nil))
	if !ok || !paths.RegisteredLink() || filepath.Base(paths.Common) != ".git" {
		return "", false
	}
	g.Dir = filepath.Dir(paths.Common)
	main, ok := worktree.Discover(g.commandContext(ctx, nil))
	if !ok || main.Root != g.Dir || main.Admin != paths.Common || main.Common != paths.Common {
		return "", false
	}
	return main.Root, true
}
