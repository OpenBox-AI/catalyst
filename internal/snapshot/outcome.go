package snapshot

import (
	"context"
	"path"
	"sort"
	"strings"
)

// maxOutcomePaths bounds the pathspecs one snapshot records; a command naming
// more is left with no outcome, which a restore judges as unverified.
const maxOutcomePaths = 512

// Outcome is what a discarding git command was expected to leave in the work
// tree, read from the command line when the snapshot was taken, before the
// command ran. A restore uses it to tell the command's own output (a file that
// holds what the command wrote, or is gone because the command removed it) from
// work done after the command.
//
// A snapshot has no Outcome when the command is one whose result is not known:
// a revision that does not resolve, a flag the reader does not know, a
// pathspec that is not a plain path (a magic or glob pathspec, a pathspec
// file), several commands that each rewrite the work tree, a command that is
// not a discard. A restore then judges a file only by HEAD and the index as
// they were.
//
// The command only reaches the files its pathspec names: Whole or Paths say
// which, and a restore counts a file as left by the command only when they
// cover it. A file the command did not name was changed by someone else.
type Outcome struct {
	// Tree is the tree the command writes tracked files from: the commit a
	// reset --hard goes to, the tree-ish a checkout or restore takes paths
	// from, the index for a checkout or restore with no source. It is empty for
	// a command that writes no file (git rm, git clean).
	Tree string `json:"tree,omitempty"`
	// Removes is set when the command also deletes the tracked files its tree
	// lacks (reset --hard, restore, git rm). A checkout of paths from a tree-ish
	// never deletes.
	Removes bool `json:"removes,omitempty"`
	// Whole is set when the command reaches every tracked file (reset --hard,
	// checkout -f <branch>, or a pathspec of the whole work tree such as "."
	// or ":/").
	Whole bool `json:"whole,omitempty"`
	// Paths are the pathspec operands of a command that names files, as paths
	// relative to the repository root (not to the directory the command ran
	// in): a path covers itself and, when it is a directory, everything under
	// it. Empty when Whole is set.
	Paths []string `json:"paths,omitempty"`
}

// covers reports whether the command reached the file at p (a slash path
// relative to the repository root).
func (o *Outcome) covers(p string) bool {
	if o.Whole {
		return true
	}
	for _, s := range o.Paths {
		if p == s || strings.HasPrefix(p, s+"/") {
			return true
		}
	}
	return false
}

// scoped reports whether the outcome says which files the command reached. A
// record made before the pathspec was recorded has a tree or a removal and
// neither Whole nor Paths: it cannot say, so a restore does not trust it. An
// outcome with neither a tree nor a removal (git clean) writes no tracked file,
// so there is nothing for a scope to say.
func (o *Outcome) scoped() bool {
	return o.Whole || len(o.Paths) > 0 || (o.Tree == "" && !o.Removes)
}

// wholeTree is an outcome that reaches every tracked file.
func wholeTree(tree string, removes bool) *Outcome {
	return &Outcome{Tree: tree, Removes: removes, Whole: true}
}

// withScope is the outcome of a command that names files: the pathspec
// operands, resolved to repository-root paths against the prefix of the
// directory the command ran in. A pathspec that is not a plain path leaves the
// outcome unknown.
func withScope(o *Outcome, prefix string, ops []string) *Outcome {
	whole, paths, ok := pathScope(prefix, ops)
	if !ok {
		return nil
	}
	o.Whole, o.Paths = whole, paths
	return o
}

// pathScope reads pathspec operands that are plain paths: no magic (":(...)",
// ":!", ":/dir"; ":/" alone names the whole tree), no glob character, no
// escape, no absolute path, nothing that leaves the work tree. Relative
// operands are relative to prefix, the command's directory within the work tree
// ("" at the root, otherwise ending in "/"). It returns the whole tree, or the
// sorted paths.
func pathScope(prefix string, ops []string) (whole bool, paths []string, ok bool) {
	if len(ops) == 0 || len(ops) > maxOutcomePaths {
		return false, nil, false
	}
	seen := map[string]bool{}
	for _, op := range ops {
		switch {
		case op == "" || strings.ContainsAny(op, "*?[\\\x00\n") || strings.HasPrefix(op, "/"):
			return false, nil, false
		case op == ":/":
			whole = true
			continue
		case strings.HasPrefix(op, ":"):
			return false, nil, false
		}
		p := path.Clean(path.Join(prefix, op))
		switch {
		case p == ".":
			whole = true
		case p == ".." || strings.HasPrefix(p, "../"):
			return false, nil, false
		case !seen[p]:
			seen[p] = true
			paths = append(paths, p)
		}
	}
	if whole {
		return true, nil, true
	}
	sort.Strings(paths)
	return false, paths, true
}

// workTreePrefix is the directory dir is in, relative to the repository root,
// as a slash path ending in "/" ("" at the root).
func workTreePrefix(ctx context.Context, dir string) (string, bool) {
	out, err := runGit(ctx, dir, nil, "rev-parse", "--show-prefix")
	if err != nil {
		return "", false
	}
	return strings.TrimRight(string(out), "\r\n"), true
}

// resolveOutcome reads the discarding commands of one work tree, which ran in
// dir (a directory of it). It returns nil unless every one of them is a command
// whose result it knows, so that an unknown command never produces a guess.
func resolveOutcome(ctx context.Context, top, dir string, snap Snapshot, discards [][]string) *Outcome {
	if len(discards) == 0 {
		return nil
	}
	prefix, ok := workTreePrefix(ctx, dir)
	if !ok {
		return nil
	}
	out := Outcome{}
	writers, removers := 0, 0
	for _, argv := range discards {
		sub, args, ok := gitCommand(argv)
		if !ok {
			return nil
		}
		var o *Outcome
		switch sub {
		case "clean":
			o = &Outcome{} // removes untracked files; tracked ones are left as they are
		case "rm":
			if o = outcomeRm(prefix, args); o != nil {
				removers++
			}
		case "reset":
			o = outcomeReset(ctx, top, snap, args)
		case "checkout":
			o = outcomeCheckout(ctx, top, prefix, snap, args)
		case "restore":
			o = outcomeRestore(ctx, top, prefix, snap, args)
		}
		if o == nil {
			return nil
		}
		if sub == "reset" || sub == "checkout" || sub == "restore" {
			writers++
			out = *o
		}
		if writers > 1 || (writers > 0 && removers > 0) {
			// Two commands that rewrite the work tree leave the second one's
			// result, which resolves against a HEAD the first has moved.
			return nil
		}
		if sub == "rm" {
			// Several removals reach what each of them names.
			out.Whole = out.Whole || o.Whole
			out.Paths = append(out.Paths, o.Paths...)
			if len(out.Paths) > maxOutcomePaths {
				return nil
			}
		}
		if removers > 0 {
			out.Removes = true
		}
	}
	if out.Whole {
		out.Paths = nil
	} else if len(out.Paths) > 0 {
		sort.Strings(out.Paths)
		uniq := out.Paths[:1]
		for _, p := range out.Paths[1:] {
			if p != uniq[len(uniq)-1] {
				uniq = append(uniq, p)
			}
		}
		out.Paths = uniq
	}
	return &out
}

// gitCommand splits a git command line into its subcommand and the arguments
// after it. Of the global options only -C and --no-pager are accepted; any
// other can change what the command reaches, and the command is then unknown.
func gitCommand(argv []string) (sub string, args []string, ok bool) {
	for i := 1; i < len(argv); i++ {
		switch a := argv[i]; {
		case a == "-C":
			i++
		case a == "--no-pager":
		case strings.HasPrefix(a, "-"):
			return "", nil, false
		default:
			return a, argv[i+1:], true
		}
	}
	return "", nil, false
}

// treeOf resolves a revision to a tree id, "" when it names no tree or could be
// read as an option.
func treeOf(ctx context.Context, top, rev string) string {
	if rev == "" || strings.HasPrefix(rev, "-") || strings.ContainsAny(rev, "\x00\n") {
		return ""
	}
	out, err := runGit(ctx, top, nil, "rev-parse", "--verify", "-q", rev+"^{tree}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// outcomeReset is reset --hard [<commit>]: every tracked file becomes the
// commit's, and files it lacks are removed.
func outcomeReset(ctx context.Context, top string, snap Snapshot, args []string) *Outcome {
	hard := false
	var ops []string
	for _, a := range args {
		switch {
		case a == "--hard":
			hard = true
		case a == "-q" || a == "--quiet":
		case strings.HasPrefix(a, "-"): // includes "--": reset --hard takes no paths
			return nil
		default:
			ops = append(ops, a)
		}
	}
	if !hard || len(ops) > 1 {
		return nil
	}
	rev := "HEAD"
	if len(ops) == 1 {
		rev = ops[0]
	}
	t := treeOf(ctx, top, rev)
	if t == "" {
		return nil
	}
	return wholeTree(t, true)
}

// outcomeCheckout is checkout of paths: from the index (checkout . or
// checkout -- .) or from a tree-ish (checkout <tree-ish> -- <paths>), or
// checkout -f <branch>, which makes the work tree the branch's. prefix is the
// directory the command ran in, within the work tree.
func outcomeCheckout(ctx context.Context, top, prefix string, snap Snapshot, args []string) *Outcome {
	force, dashdash := false, false
	var before, after []string
	for _, a := range args {
		switch {
		case dashdash:
			after = append(after, a)
		case a == "--":
			dashdash = true
		case a == "-f" || a == "--force":
			force = true
		case a == "-q" || a == "--quiet":
		case strings.HasPrefix(a, "-"):
			return nil
		default:
			before = append(before, a)
		}
	}
	fromIndex := func(paths []string) *Outcome {
		if snap.IndexTree == "" {
			return nil
		}
		return withScope(&Outcome{Tree: snap.IndexTree}, prefix, paths)
	}
	fromRev := func(rev string, paths []string) *Outcome {
		if t := treeOf(ctx, top, rev); t != "" {
			return withScope(&Outcome{Tree: t}, prefix, paths)
		}
		return nil
	}
	switch {
	case dashdash && len(after) > 0 && len(before) == 0:
		return fromIndex(after)
	case dashdash && len(after) > 0 && len(before) == 1:
		return fromRev(before[0], after)
	case !dashdash && len(before) == 1 && before[0] == ".":
		return fromIndex(before)
	case !dashdash && len(before) == 1 && force:
		// checkout -f <branch>: no pathspec, the whole work tree.
		if t := treeOf(ctx, top, before[0]); t != "" {
			return wholeTree(t, true)
		}
	case !dashdash && len(before) >= 2:
		return fromRev(before[0], before[1:]) // the rest are paths
	}
	return nil
}

// outcomeRestore is git restore of the work tree: from the index by default,
// from --source otherwise (HEAD when --staged names the index too). Paths are
// removed when the source lacks them.
func outcomeRestore(ctx context.Context, top, prefix string, snap Snapshot, args []string) *Outcome {
	var src string
	var paths []string
	staged, worktree, dashdash := false, false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case dashdash:
			paths = append(paths, a)
		case a == "--":
			dashdash = true
		case a == "-q" || a == "--quiet":
		case a == "-S" || a == "--staged":
			staged = true
		case a == "-W" || a == "--worktree":
			worktree = true
		case a == "-s" || a == "--source":
			i++
			if i >= len(args) {
				return nil
			}
			src = args[i]
		case strings.HasPrefix(a, "--source="):
			src = strings.TrimPrefix(a, "--source=")
		case strings.HasPrefix(a, "-"):
			return nil
		default:
			paths = append(paths, a)
		}
	}
	if len(paths) == 0 || (staged && !worktree) {
		return nil // not a restore of the work tree
	}
	if src == "" && staged {
		src = "HEAD"
	}
	if src == "" {
		if snap.IndexTree == "" {
			return nil
		}
		return withScope(&Outcome{Tree: snap.IndexTree}, prefix, paths)
	}
	if t := treeOf(ctx, top, src); t != "" {
		return withScope(&Outcome{Tree: t, Removes: true}, prefix, paths)
	}
	return nil
}

// outcomeRm is git rm -f / -r: the tracked files its pathspec names are removed
// from the work tree (and the index). Any other flag (--cached, a dry run, a
// pathspec file) is not read.
func outcomeRm(prefix string, args []string) *Outcome {
	var paths []string
	dashdash := false
	for _, a := range args {
		switch {
		case dashdash:
			paths = append(paths, a)
		case a == "--":
			dashdash = true
		case a == "--force" || a == "--recursive" || a == "--quiet":
		case strings.HasPrefix(a, "--"):
			return nil
		case strings.HasPrefix(a, "-") && a != "-":
			if strings.Trim(a[1:], "frq") != "" {
				return nil
			}
		default:
			paths = append(paths, a)
		}
	}
	return withScope(&Outcome{Removes: true}, prefix, paths)
}
