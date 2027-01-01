package snapshot

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// RemovalRule is the trigger of a snapshot taken before files are deleted.
const RemovalRule = "dangerous_commands/rm"

// ErrNothingToSave is a removal of files that a snapshot does not need to
// hold: files outside a work tree, missing files, or files that a tool makes
// again.
var ErrNothingToSave = errors.New("snapshot: the removal reaches no file worth saving")

// The most ignored files a removal saves. A folder over a limit is one that a
// tool made, such as installed packages.
const (
	maxRemovalFiles = 2000
	maxRemovalBytes = 20 << 20
)

// Removal is what one command deletes in one work tree.
type Removal struct {
	// Root is the top folder of the work tree. Paths are inside it, relative,
	// with slashes.
	Root  string
	Paths []string
}

// Removals lists the files and folders that the rm and find -delete calls of a
// shell command name. It is a best effort: a name it cannot read is left out.
// It decides only what is backed up and never whether the command may run.
func Removals(in check.Input) []Removal {
	if in.Kind != check.KindShell {
		return nil
	}
	cmd, found := shellcmd.FromToolInput(in.Input)
	if !found {
		return nil
	}
	var out []Removal
	for _, c := range shellcmd.Parse(cmd, in.Cwd, in.Home).Calls {
		if c.Cwd == "" {
			continue
		}
		var names []string
		switch c.Name {
		case "rm", "unlink", "rmdir":
			names = c.Operands
		case "find":
			if slices.Contains(c.Argv, "-delete") || slices.Contains(c.Argv, "rm") {
				for _, a := range c.Argv[1:] {
					if strings.HasPrefix(a, "-") || a == "(" || a == "!" {
						break
					}
					names = append(names, a)
				}
			}
		}
		for _, n := range names {
			if strings.ContainsAny(n, "$`") {
				continue
			}
			if rest, ok := strings.CutPrefix(n, "~/"); ok {
				n = filepath.Join(in.Home, rest)
			}
			if !filepath.IsAbs(n) {
				n = filepath.Join(c.Cwd, n)
			}
			matches := []string{n}
			if strings.ContainsAny(n, "*?[") {
				matches, _ = filepath.Glob(n)
			}
			for _, m := range matches {
				root, rel, ok := inWorkTree(m)
				if !ok {
					continue
				}
				i := slices.IndexFunc(out, func(r Removal) bool { return r.Root == root })
				if i < 0 {
					i, out = len(out), append(out, Removal{Root: root})
				}
				out[i].Paths = append(out[i].Paths, rel)
			}
		}
	}
	return out
}

// inWorkTree places an existing file or folder in the Git work tree that holds
// it. The work tree itself and Git's own folder are not in one.
func inWorkTree(p string) (root, rel string, ok bool) {
	p = filepath.Clean(p)
	if _, err := os.Lstat(p); err != nil {
		return "", "", false
	}
	// The folder can be reached through a link. The last name is what goes.
	dir, err := filepath.EvalSymlinks(filepath.Dir(p))
	if err != nil {
		return "", "", false
	}
	for root = dir; ; root = filepath.Dir(root) {
		if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
			break
		}
		if root == filepath.Dir(root) {
			return "", "", false
		}
	}
	rel, err = filepath.Rel(root, filepath.Join(dir, filepath.Base(p)))
	if err != nil || rel == "." {
		return "", "", false
	}
	rel = filepath.ToSlash(rel)
	return root, rel, rel != ".git" && !strings.HasPrefix(rel, ".git/")
}

// remade are folders that a tool fills again. Saving them costs time and
// protects nothing.
var remade = regexp.MustCompile(`(?:^|/)(?:node_modules|__pycache__|\.venv|venv|\.cache|\.pytest_cache|\.mypy_cache|\.ruff_cache|\.next|\.turbo|\.gradle|\.terraform)/`)

// private are ignored files that hold secrets. A backup would keep a copy of a
// secret that the developer wanted gone.
var private = regexp.MustCompile(`(?i)(?:^|/)(?:\.env(?:\.[^/]*)?|\.netrc|\.npmrc|\.pypirc|\.pgpass|id_[a-z0-9]+|[^/]*credentials?[^/]*|[^/]*secrets?[^/]*|[^/]*\.(?:pem|key|p12|pfx|jks|keystore))$`)

// TakeRemoval snapshots the work tree before a removal. It also saves the
// ignored files that the removal names, which Git cannot bring back, except
// for files that hold secrets and files that a tool makes again.
func TakeRemoval(ctx context.Context, o Options, r Removal) (Snapshot, error) {
	ictx, cancel := context.WithTimeout(ctx, hardTime)
	defer cancel()
	list := func(args ...string) ([]string, error) {
		out, err := runGit(ictx, r.Root, []string{"GIT_LITERAL_PATHSPECS=1"}, append(append([]string{"ls-files", "-z"}, args...), append([]string{"--"}, r.Paths...)...)...)
		if err != nil {
			return nil, err
		}
		var files []string
		for _, f := range bytes.Split(out, []byte{0}) {
			if len(f) > 0 && !bytes.HasSuffix(f, []byte{'/'}) {
				files = append(files, string(f))
			}
		}
		return files, nil
	}
	tracked, err := list()
	if err != nil {
		return Snapshot{}, err
	}
	untracked, err := list("--others", "--exclude-standard")
	if err != nil {
		return Snapshot{}, err
	}
	ignored, err := list("--others", "--ignored", "--exclude-standard")
	if err != nil {
		return Snapshot{}, err
	}
	ignored = slices.DeleteFunc(ignored, func(f string) bool { return remade.MatchString(f) || private.MatchString(f) })
	var size int64
	for _, f := range ignored[:min(len(ignored), maxRemovalFiles)] {
		if fi, err := os.Lstat(filepath.Join(r.Root, filepath.FromSlash(f))); err == nil {
			size += fi.Size()
		}
	}
	if len(ignored) > maxRemovalFiles || size > maxRemovalBytes {
		ignored = nil
	}
	if len(tracked)+len(untracked)+len(ignored) == 0 {
		return Snapshot{}, ErrNothingToSave
	}
	o.Trigger = []string{RemovalRule}
	if len(o.Discards) > 0 {
		o.Discards = nil // two changes in one command: what is left is not known
	} else {
		o.Discards = [][]string{append([]string{"git", "rm", "-f", "--"}, r.Paths...)}
	}
	return take(ctx, o, r.Root, ignored)
}
