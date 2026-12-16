package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// LinkedWorktreeRoot verifies the repository Git discovers from Dir against
// the checkout registered in its common directory. A copied .git file alone
// still passes rev-parse, but the registration points to the original checkout.
func (g Git) LinkedWorktreeRoot(ctx context.Context) (string, bool) {
	cmd := g.commandContext(ctx, []string{"rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir"})
	var env []string
	for _, entry := range cmd.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(strings.ToUpper(name), "GIT_") {
			env = append(env, entry)
		}
	}
	cmd.Env = readOnlyEnv(env)
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	paths := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(paths) != 3 {
		return "", false
	}
	for i, path := range paths {
		path = filepath.FromSlash(strings.TrimSuffix(path, "\r"))
		if !filepath.IsAbs(path) {
			return "", false
		}
		paths[i], err = filepath.EvalSymlinks(path)
		if err != nil {
			return "", false
		}
	}
	root, admin, common := paths[0], paths[1], paths[2]
	rel, err := filepath.Rel(filepath.Join(common, "worktrees"), filepath.Dir(admin))
	if err != nil || rel != "." {
		return "", false
	}
	backlink := filepath.Join(admin, "gitdir")
	info, err := os.Lstat(backlink)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 128<<10 {
		return "", false
	}
	data, err := os.ReadFile(backlink)
	if err != nil {
		return "", false
	}
	target := filepath.FromSlash(strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"))
	if filepath.Base(target) != ".git" {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(admin, target)
	}
	marker := filepath.Join(root, ".git")
	info, err = os.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	target, err = filepath.EvalSymlinks(target)
	if err != nil {
		return "", false
	}
	rel, err = filepath.Rel(marker, target)
	return root, err == nil && rel == "."
}
