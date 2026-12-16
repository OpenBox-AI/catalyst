package multiplayer

import (
	"os"
	"path/filepath"
	"strings"
)

// Identify names the repository a checkout belongs to and its current
// branch, reading git's files directly (no git process: it runs in a hook).
// repo is the git common directory, which a repository and all its linked
// worktrees share; outside git it is the checkout itself and branch is "".
// A detached HEAD has no branch.
func Identify(checkout string) (repo, branch string) {
	for dir := checkout; ; {
		dotgit := filepath.Join(dir, ".git")
		fi, err := os.Lstat(dotgit)
		if err == nil {
			gitdir := dotgit
			if !fi.IsDir() {
				gitdir = linkedGitDir(dir, dotgit)
				if gitdir == "" {
					return checkout, ""
				}
			}
			return commonDir(gitdir), headBranch(gitdir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return checkout, ""
		}
		dir = parent
	}
}

// linkedGitDir reads a linked worktree's .git file ("gitdir: <path>").
func linkedGitDir(dir, dotgit string) string {
	b, err := os.ReadFile(dotgit)
	if err != nil {
		return ""
	}
	p, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return ""
	}
	p = strings.TrimSpace(p)
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return filepath.Clean(p)
}

// commonDir is the directory a worktree's git dir names in its commondir
// file, or the git dir itself.
func commonDir(gitdir string) string {
	b, err := os.ReadFile(filepath.Join(gitdir, "commondir"))
	if err != nil {
		return resolved(gitdir)
	}
	c := strings.TrimSpace(string(b))
	if !filepath.IsAbs(c) {
		c = filepath.Join(gitdir, c)
	}
	return resolved(filepath.Clean(c))
}

func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func headBranch(gitdir string) string {
	b, err := os.ReadFile(filepath.Join(gitdir, "HEAD"))
	if err != nil {
		return ""
	}
	ref, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "ref: refs/heads/")
	if !ok {
		return ""
	}
	return ref
}
