// Package worktree verifies Git checkout identities without relying on a remote name.
package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Paths are the canonical locations Git reports for a working tree.
type Paths struct {
	Root, Admin, Common string
}

// Discover runs rev-parse on a Git command configured with the checkout and context.
// Ignore inherited Git overrides so another checkout cannot supply its identity.
func Discover(cmd *exec.Cmd) (Paths, bool) {
	cmd.Args = append(cmd.Args, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir")
	var env []string
	for _, entry := range cmd.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(strings.ToUpper(name), "GIT_") && name != "LC_ALL" && name != "LANGUAGE" {
			env = append(env, entry)
		}
	}
	cmd.Env = append(env, "GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "LANGUAGE=C")
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return Paths{}, false
	}
	paths := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(paths) != 3 {
		return Paths{}, false
	}
	for i, path := range paths {
		path = filepath.FromSlash(strings.TrimSuffix(path, "\r"))
		if !filepath.IsAbs(path) {
			return Paths{}, false
		}
		paths[i], err = filepath.EvalSymlinks(path)
		if err != nil {
			return Paths{}, false
		}
	}
	return Paths{paths[0], paths[1], paths[2]}, true
}

// RegisteredLink checks that Git's administrative directory names this checkout back.
func (p Paths) RegisteredLink() bool {
	root, admin, common := p.Root, p.Admin, p.Common
	rel, err := filepath.Rel(filepath.Join(common, "worktrees"), filepath.Dir(admin))
	if err != nil || rel != "." {
		return false
	}
	backlink := filepath.Join(admin, "gitdir")
	info, err := os.Lstat(backlink)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 128<<10 {
		return false
	}
	data, err := os.ReadFile(backlink)
	if err != nil {
		return false
	}
	target := filepath.FromSlash(strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"))
	if filepath.Base(target) != ".git" {
		return false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(admin, target)
	}
	marker := filepath.Join(root, ".git")
	info, err = os.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	target, err = filepath.EvalSymlinks(target)
	if err != nil {
		return false
	}
	rel, err = filepath.Rel(marker, target)
	return err == nil && rel == "."
}
