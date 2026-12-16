package snapshot

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// maxGitFile bounds a git config or pointer file read on the hook path; a
// real one is a few KiB.
const maxGitFile = 1 << 20

// gitStaysInTree reports that git run in dir, a temporary tree, finds a
// repository whose work tree is that temporary area and nowhere else, as an
// earlier call may have left it set up on disk. It reads what git reads:
// the first .git above dir (an ancestor outside the temporary area counts,
// as git keeps looking there), that repository's config, and for a linked
// worktree its back-link and the common config. A work tree named in any
// of them, an included config file, a .git file pointing elsewhere without
// a matching back-link, a .git link, a repository outside the temporary
// area, or anything that cannot be read means it may reach elsewhere. No
// repository anywhere is fine: git refuses to run.
func gitStaysInTree(dir, project string) bool {
	real, ok := resolveExisting(dir)
	if !ok || !check.Scratch(real, project) {
		return false
	}
	for d := real; ; {
		info, err := os.Lstat(filepath.Join(d, ".git"))
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return false
		default:
			return check.Scratch(d, project) && repoStaysInTree(d, info)
		}
		parent := filepath.Dir(d)
		if parent == d {
			return true
		}
		d = parent
	}
}

// resolveExisting resolves links in the deepest part of p that exists (the
// rest is created later by the script, inside it).
func resolveExisting(p string) (string, bool) {
	rest := ""
	for {
		real, err := filepath.EvalSymlinks(p)
		if err == nil {
			return filepath.Join(real, rest), true
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", false
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", false
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// repoStaysInTree reads the repository whose .git entry is in tree.
func repoStaysInTree(tree string, info fs.FileInfo) bool {
	dotGit := filepath.Join(tree, ".git")
	switch {
	case info.IsDir():
		return gitConfigKeepsTree(filepath.Join(dotGit, "config"))
	case !info.Mode().IsRegular():
		return false
	}
	gitdir, ok := readGitPointer(dotGit, "gitdir: ")
	if !ok {
		return false
	}
	gitdir = canon(gitdir)
	if inside(gitdir, tree) {
		return gitConfigKeepsTree(filepath.Join(gitdir, "config"))
	}
	// A linked worktree: its git dir names this .git file back, and
	// neither its own config nor the common one names a work tree.
	back, ok := readGitPointer(filepath.Join(gitdir, "gitdir"), "")
	if !ok || canon(back) != canon(dotGit) {
		return false
	}
	common := gitdir
	switch c, err := readGitPointerFile(filepath.Join(gitdir, "commondir"), ""); {
	case err == nil:
		common = c
	case !errors.Is(err, fs.ErrNotExist):
		return false
	}
	return gitConfigKeepsTree(filepath.Join(gitdir, "config.worktree")) && gitConfigKeepsTree(filepath.Join(common, "config"))
}

// readGitPointer reads a one-line git pointer file (prefix "gitdir: " for a
// .git file); a relative path is relative to the file's directory.
func readGitPointer(path, prefix string) (string, bool) {
	p, err := readGitPointerFile(path, prefix)
	return p, err == nil
}

// errNotAPointer is a pointer file without the line git expects.
var errNotAPointer = errors.New("not a git pointer file")

// readGitPointerFile is readGitPointer with the read's error: the file is
// read only when it is a regular file (never a link, FIFO or device the
// agent put there) of bounded size.
func readGitPointerFile(path, prefix string) (string, error) {
	b, err := devconfig.ReadRegularNoFollow(path, maxGitFile)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])
	if !strings.HasPrefix(line, prefix) {
		return "", errNotAPointer
	}
	p := strings.TrimSpace(strings.TrimPrefix(line, prefix))
	if p == "" {
		return "", errNotAPointer
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(filepath.Dir(path), p)
	}
	return filepath.Clean(p), nil
}

// gitConfigKeepsTree reports a git config file that names no work tree and
// includes no other file. A file that does not exist names nothing; one
// that cannot be read (a link, FIFO or device, too large, an error) may
// name anything.
func gitConfigKeepsTree(path string) bool {
	b, err := devconfig.ReadRegularNoFollow(path, maxGitFile)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	section := ""
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") {
			end := strings.Index(l, "]")
			if end < 0 {
				return false
			}
			section = strings.ToLower(strings.Fields(l[1:end] + " ")[0])
			if section == "include" || section == "includeif" {
				return false
			}
			l = strings.TrimSpace(l[end+1:])
		}
		key := strings.ToLower(strings.TrimSpace(strings.SplitN(l, "=", 2)[0]))
		if section == "core" && key == "worktree" {
			return false
		}
	}
	return true
}

// canon is p with its links resolved, or cleaned when it cannot be.
func canon(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

// inside reports p at or under dir.
func inside(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
