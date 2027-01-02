package snapshot

import (
	"bytes"
	"cmp"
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

// private are ignored files that hold secrets, by name or by folder. A backup would keep a copy of a
// secret that the developer wanted gone.
var private = regexp.MustCompile(`(?i)(?:^|/)(?:\.(?:ssh|aws|gnupg|kube)/.*|[^/]*(?:credential|secret)[^/]*(?:/.*)?|\.env(?:\.[^/]*)?|\.envrc|[^/]*\.env|[^/]*\.tfvars(?:\.json)?|kubeconfig|\.netrc|\.npmrc|\.pypirc|\.pgpass|id_[a-z0-9]+|[^/]*\.(?:pem|key|p12|pfx|jks|keystore|kubeconfig))$`)

// IgnoredFiles are the ignored files that a command deletes, which Git cannot
// bring back.
type IgnoredFiles struct {
	// Dir is the folder that Paths are in.
	Dir string
	// Paths are pathspecs; none means the whole of Dir.
	Paths []string
	// Literal takes Paths as plain names.
	Literal bool
	// FilesOnly leaves ignored folders alone: git clean without -d and paths.
	FilesOnly bool
	// Except are the patterns of files that the command keeps (git clean -e).
	Except []string
}

// list names files under the paths, relative to the top of the work tree.
func (i IgnoredFiles) list(ctx context.Context, args ...string) ([]string, error) {
	entries, err := i.entries(ctx, args...)
	return slices.DeleteFunc(entries, func(f string) bool { return strings.HasSuffix(f, "/") }), err
}

// entries is list with the folders that Git reports, which end in a slash.
func (i IgnoredFiles) entries(ctx context.Context, args ...string) ([]string, error) {
	var env []string
	if i.Literal {
		env = []string{"GIT_LITERAL_PATHSPECS=1"}
	}
	out, err := runGit(ctx, i.Dir, env, append(append(append([]string{"ls-files", "--full-name", "-z"}, args...), "--"), i.Paths...)...)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, f := range bytes.Split(out, []byte{0}) {
		if len(f) > 0 {
			found = append(found, string(f))
		}
	}
	return found, nil
}

// units are the ignored files that the command deletes, in the groups that are
// saved whole or not at all: the files that a removal names, or for a clean each
// folder that an ignore rule covers and each other file.
func (i IgnoredFiles) units(ctx context.Context) (map[string][]string, error) {
	files, err := i.list(ctx, "--others", "--ignored", "--exclude-standard")
	if err != nil || len(files) == 0 {
		return nil, err
	}
	if i.Literal {
		return map[string][]string{"": files}, nil
	}
	// Git can't group the files when the command runs deep inside an ignored
	// folder; each file is then a unit of its own.
	folders, ungrouped := i.entries(ctx, "--others", "--ignored", "--exclude-standard", "--directory")
	if ungrouped != nil && ctx.Err() != nil {
		return nil, ungrouped
	}
	kept := map[string]bool{}
	if len(i.Except) > 0 {
		args := []string{"--others", "--ignored"}
		for _, pattern := range i.Except {
			args = append(args, "--exclude="+pattern)
		}
		keeps, err := i.list(ctx, args...)
		if err != nil {
			return nil, err
		}
		for _, f := range keeps {
			kept[f] = true
		}
	}
	here := "" // the command's folder, which it cleans even inside an ignored one
	if i.FilesOnly {
		out, err := runGit(ctx, i.Dir, nil, "rev-parse", "--show-prefix")
		if err != nil {
			return nil, err
		}
		here = strings.TrimRight(string(out), "\r\n")
	}
	isFolder := map[string]bool{}
	for _, f := range folders {
		isFolder[f] = strings.HasSuffix(f, "/")
	}
	out := map[string][]string{}
	for _, f := range files {
		if kept[f] {
			continue
		}
		unit := f
		for at := strings.LastIndexByte(f, '/'); at >= 0; at = strings.LastIndexByte(f[:at], '/') {
			if isFolder[f[:at+1]] {
				unit = f[:at+1]
				break
			}
		}
		if i.FilesOnly && (unit != f || ungrouped != nil) && (ungrouped == nil && !strings.HasPrefix(here, unit) || strings.Contains(f[len(here):], "/")) {
			continue
		}
		out[unit] = append(out[unit], f)
	}
	return out, nil
}

// worthSaving lists the ignored files to save: not the ones that hold secrets
// and not the ones that a tool makes again. What a removal names comes first.
// After that the smallest units come first, so a large build folder does not
// cost the developer a small file beside it. missed says why files were left out.
func worthSaving(ctx context.Context, top string, sets []IgnoredFiles) (files []string, missed string, err error) {
	type unit struct {
		name  string
		files []string
		size  int64
	}
	saved, left := map[string]bool{}, map[string]bool{}
	var total int64
	for _, literal := range []bool{true, false} {
		for _, set := range sets {
			if set.Literal != literal {
				continue
			}
			found, err := set.units(ctx)
			if err != nil {
				return files, missed, err
			}
			var units []unit
			for name, listed := range found {
				u := unit{name: name}
				for _, f := range listed {
					if saved[f] || remade.MatchString(f) || private.MatchString(f) {
						continue
					}
					u.files = append(u.files, f)
					if fi, err := os.Lstat(filepath.Join(top, filepath.FromSlash(f))); err == nil {
						u.size += fi.Size()
					}
				}
				units = append(units, u)
			}
			slices.SortFunc(units, func(a, b unit) int { return cmp.Or(cmp.Compare(a.size, b.size), cmp.Compare(a.name, b.name)) })
			for _, u := range units {
				fits := len(files)+len(u.files) <= maxRemovalFiles && total+u.size <= maxRemovalBytes
				if fits {
					files, total = append(files, u.files...), total+u.size
				}
				for _, f := range u.files {
					if saved[f] = fits; fits {
						delete(left, f)
					} else {
						left[f] = true
					}
				}
			}
		}
	}
	if len(left) > 0 {
		missed = "ignored_too_large"
	}
	slices.Sort(files)
	return files, missed, nil
}

// TakeRemoval snapshots the work tree before a removal. It also saves the
// ignored files that the removal names, which Git cannot bring back, except
// for files that hold secrets and files that a tool makes again.
func TakeRemoval(ctx context.Context, o Options, r Removal) (Snapshot, error) {
	ictx, cancel := context.WithTimeout(ctx, hardTime)
	defer cancel()
	set := IgnoredFiles{Dir: r.Root, Paths: r.Paths, Literal: true}
	tracked, err := set.list(ictx)
	if err != nil {
		return Snapshot{}, err
	}
	untracked, err := set.list(ictx, "--others", "--exclude-standard")
	if err != nil {
		return Snapshot{}, err
	}
	ignored, missed, err := worthSaving(ictx, r.Root, []IgnoredFiles{set})
	if err != nil {
		return Snapshot{}, err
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
	snap, err := take(ctx, o, r.Root, ignored)
	snap.Missed = missed
	return snap, err
}
