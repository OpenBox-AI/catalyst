package snapshot

import (
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// gitEnv matches an assignment to any git environment variable.
var gitEnv = regexp.MustCompile(`\bGIT_[A-Z0-9_]+=`)

// throwawayTree reports a git call in a temporary tree that can only reach
// that tree: no global option but -C (no --work-tree, --git-dir or -c), no
// git environment variable set anywhere in the script, no earlier call
// that writes, links, configures git, or whose writes cannot be read, and
// nothing an earlier call left on disk points git elsewhere
// (gitStaysInTree). A fresh mktemp directory is the one earlier write
// allowed: it is new and empty.
func throwawayTree(in check.Input, c shellcmd.Call, before []shellcmd.Call) bool {
	if !gitStaysInTree(c.Cwd, in.Cwd) {
		return false
	}
	for f := range c.Flags {
		if strings.HasPrefix(f, "git:") && f != "git:C" {
			return false
		}
	}
	if slices.ContainsFunc(c.Wrappers, func(w string) bool { return strings.HasPrefix(w, "GIT_") }) {
		return false
	}
	if cmd, ok := shellcmd.FromToolInput(in.Input); !ok || gitEnv.MatchString(cmd) {
		return false
	}
	for _, p := range before {
		switch {
		case !p.NameLiteral(), p.Name == "ln", p.Name == "git" && len(p.Operands) > 0 && p.Operands[0] == "config":
			return false
		}
		eff := shellcmd.CallEffect(p)
		if len(eff.Changes) > 0 || eff.Kind == shellcmd.EffectUnknown {
			return false
		}
	}
	return true
}

// discardKind is the snapshot trigger for a git call when it throws away changes the
// developer has not committed or saved elsewhere: reset --hard and read-tree
// -u --reset; clean -f (untracked files; -d adds directories, -x ignored
// ones); checkout and restore of the work tree, checkout -f, switch -f or
// --discard-changes, checkout of paths from a tree-ish, checkout-index -f; rm
// -f or -r of tracked files; stash drop; and worktree remove --force.
func discardKind(c shellcmd.Call) (string, bool) {
	if len(c.Operands) == 0 || !c.OperandLiteral(0) || c.Flags["help"] || c.Flags["h"] || c.Flags["version"] {
		return "", false
	}
	rest := c.Operands[1:]
	switch c.Operands[0] {
	case "reset":
		if c.Flags["hard"] {
			return "dangerous_commands/git-reset-hard", true
		}
	case "read-tree":
		if c.Flags["reset"] && c.Flags["u"] {
			return "dangerous_commands/git-reset-hard", true
		}
	case "clean":
		if c.Flags["force"] && !c.Flags["dry-run"] {
			return "dangerous_commands/git-clean-force", true
		}
	case "checkout":
		// A second operand is a path taken from the tree-ish the first names:
		// a branch switch takes one.
		if c.Flags["force"] || (c.Flags["--"] && len(rest) > 0) || slices.Contains(rest, ".") || checkoutNamesPaths(c) {
			return "dangerous_commands/git-checkout-discard", true
		}
	case "switch":
		if c.Flags["force"] || c.Flags["discard-changes"] {
			return "dangerous_commands/git-checkout-discard", true
		}
	case "checkout-index":
		if c.Flags["force"] || c.Flags["f"] {
			return "dangerous_commands/git-checkout-discard", true
		}
	case "restore":
		if len(rest) > 0 && (!c.Flags["staged"] || c.Flags["worktree"]) {
			return "dangerous_commands/git-checkout-discard", true
		}
	case "rm":
		// --cached leaves the files in the work tree; -n deletes nothing.
		if (c.Flags["f"] || c.Flags["force"] || c.Flags["r"] || c.Flags["recursive"]) && !c.Flags["cached"] && !c.Flags["n"] && !c.Flags["dry-run"] {
			return "dangerous_commands/git-rm-force", true
		}
	case "stash":
		if len(rest) > 0 && rest[0] == "drop" {
			return "dangerous_commands/git-stash-drop", true
		}
	case "worktree":
		if len(rest) > 0 && rest[0] == "remove" && (c.Flags["force"] || c.Flags["f"]) {
			return "dangerous_commands/git-worktree-remove-force", true
		}
	}
	return "", false
}

// checkoutFlags are the flags of git checkout the parse knows the arity of,
// so its operands are exactly what the command names.
var checkoutFlags = map[string]bool{"force": true, "quiet": true, "patch": true, "merge": true, "track": true, "ours": true, "theirs": true,
	"orphan": true, "detach": true, "b": true, "B": true, "f": true, "q": true, "p": true, "m": true, "t": true, "l": true, "--": true}

// checkoutNamesPaths reports a git checkout of two or more operands: the
// first names a tree-ish and the rest the paths taken from it (a branch
// switch takes one). It stays silent when a flag the parse does not know
// might take an operand of its own (--inter-hunk-context 3).
func checkoutNamesPaths(c shellcmd.Call) bool {
	if len(c.Operands) < 3 {
		return false
	}
	for f := range c.Flags {
		if !checkoutFlags[f] {
			return false
		}
	}
	return true
}

// DiscardTarget is a work tree a git command discards changes in, and its historical snapshot trigger.
type DiscardTarget struct {
	Rule string
	// Dir is the directory the command runs in; the work tree is the one that
	// contains it.
	Dir string
	// Ignored are the ignored files the command deletes too (git clean -x).
	Ignored *IgnoredFiles
}

// Discards is what a shell command throws away, as far as a backup goes.
type Discards struct {
	Targets []DiscardTarget
	// Exact reports that what the discards leave can be told before the command
	// runs: nothing ahead of them can move HEAD, the index or the settings.
	Exact bool
	// Missed says why a discard, or a part of one, gets no backup.
	Missed []string
}

// FindDiscards lists the work trees in which a shell command discards work, for
// a backup before it runs. Whatever else the command does, a backup of the
// files as they are is worth having, so it leaves out only a discard whose work
// tree the command does not show and work that no backup of it holds. It
// decides what is saved and never whether the command may run or can be undone:
// that is DiscardTargets.
func FindDiscards(in check.Input) (d Discards) {
	if in.Kind != check.KindShell {
		return d
	}
	cmd, found := shellcmd.FromToolInput(in.Input)
	if !found {
		return d
	}
	p := shellcmd.Parse(cmd, in.Cwd, in.Home)
	miss := func(why string) {
		if !slices.Contains(d.Missed, why) {
			d.Missed = append(d.Missed, why)
		}
	}
	d.Exact = p.Flat && len(p.Assigned) == 0 && len(p.Homes) == 0 && !p.HomeEdits && !p.UnreadAssign
	settled := true // every call so far is a readable discard or inert
	moved := ""     // why the work tree is not the one the folder says
	if gitEnvAssigned.MatchString(cmd) {
		moved = "git_variable_set"
	}
	popped := false
	for i, c := range p.Calls {
		kind, discards := "", false
		if c.Name == "git" {
			kind, discards = discardKind(c)
		}
		if !discards {
			settled = settled && inertCall(c)
			if moved == "" {
				moved = movesGit(c)
			}
			popped = popped || c.Name == "git" && len(c.Operands) > 1 && c.Operands[0] == "stash" && (c.Operands[1] == "pop" || c.Operands[1] == "apply")
			continue
		}
		switch {
		case kind == "dangerous_commands/git-stash-drop":
			miss("stash")
			continue
		case kind == "dangerous_commands/git-worktree-remove-force":
			miss("other_work_tree")
			continue
		case c.Operands[0] == "checkout-index" && slices.ContainsFunc(c.Argv, func(a string) bool { return strings.HasPrefix(a, "--prefix") }):
			continue // writes the files somewhere else and discards nothing here
		case moved != "":
			miss(moved)
			continue
		case redirectsGit(c):
			miss("other_work_tree")
			continue
		case c.Cwd == "" || c.Reorders && slices.ContainsFunc(p.Calls[i+1:], changesFolder):
			miss("folder_unknown")
			continue
		case c.Flags["recurse-submodules"]:
			miss("submodule_recurse")
			continue
		}
		if kind == "dangerous_commands/git-checkout-discard" && check.Scratch(c.Cwd, in.Cwd) {
			if throwawayTree(in, c, p.Calls[:i]) {
				continue
			}
			if !gitStaysInTree(c.Cwd, in.Cwd) {
				miss("other_work_tree")
				continue
			}
		}
		if popped {
			miss("stash") // what it brings back is not there yet
		}
		d.Exact = d.Exact && settled && quietCall(c, discardWrappers) && !snapshotCannotHoldTree(c)
		t := DiscardTarget{Rule: kind, Dir: c.Cwd}
		if kind == "dangerous_commands/git-clean-force" {
			if c.Flags["x"] || c.Flags["X"] {
				t.Ignored = &IgnoredFiles{Dir: c.Cwd, Paths: cleanPaths(c), FilesOnly: !c.Flags["d"] && len(c.Operands) == 1}
				if c.Flags["x"] { // with -X the patterns add files
					t.Ignored.Except = cleanKeeps(c)
				}
			}
			if forceCount(c) >= 2 {
				miss("nested_repositories")
			}
		}
		d.Targets = append(d.Targets, t)
	}
	if reflogDropped(p.Calls) && len(d.Targets) > 0 {
		// The command also drops the history that the backup reads files from.
		d.Targets = nil
		miss("history_removed")
	}
	return d
}

// changesFolder is a call that changes the folder of the calls after it.
func changesFolder(c shellcmd.Call) bool {
	return c.Name == "cd" || c.Name == "pushd" || c.Name == "popd"
}

// gitSettingsFile names a file that tells Git where a work tree is.
var gitSettingsFile = regexp.MustCompile(`(?i)(?:^|[/\\])(?:\.git[/\\](?:config(?:\.worktree)?|commondir|gitdir)|\.git|\.gitconfig)$`)

// treeSettings are the Git settings that change which files a command reaches.
var treeSettings = regexp.MustCompile(`(?i)^(?:core\.(?:worktree|bare)|submodule\.recurse|include(?:if)?\.|alias\.)`)

// movesGit says why a call ahead of a discard may have Git work in another tree
// than the folder shows, or "".
func movesGit(c shellcmd.Call) string {
	const changed = "git_settings_changed"
	if c.Name == "git" && len(c.Operands) > 0 && c.Operands[0] == "config" && !gitConfigReads(c) {
		for _, a := range c.Argv[1:] {
			if treeSettings.MatchString(a) {
				return changed
			}
		}
	}
	for _, r := range c.Redirects {
		if r.Output() && gitSettingsFile.MatchString(r.Target) {
			return changed
		}
	}
	for _, e := range shellcmd.CallEffect(c).Changes {
		if gitSettingsFile.MatchString(e.Path) {
			return changed
		}
	}
	return ""
}

// redirectsGit reports a git call whose own options name another work tree or
// repository, or a setting that does.
func redirectsGit(c shellcmd.Call) bool {
	for f := range c.Flags {
		switch g, ok := strings.CutPrefix(f, "git:"); {
		case !ok, g == "C", g == "no-pager", g == "p", g == "paginate", g == "no-optional-locks":
		case g == "c":
			for _, v := range c.FlagArgs[f] {
				if treeSettings.MatchString(v) {
					return true
				}
			}
		default:
			return true
		}
	}
	return false
}

// cleanPaths are the pathspecs of a git clean, empty when it reaches its whole
// folder or they cannot be read.
func cleanPaths(c shellcmd.Call) []string {
	for i, op := range c.Operands[1:] {
		if !c.OperandLiteral(i+1) || strings.HasPrefix(op, "~") {
			return nil
		}
	}
	return c.Operands[1:]
}

// cleanKeeps are the patterns that a git clean keeps with -e; none when the
// shell expands one, which can turn it into paths to delete, or xargs fills in.
func cleanKeeps(c shellcmd.Call) (patterns []string) {
	if slices.Contains(c.Wrappers, "xargs") {
		return nil
	}
	for _, flag := range []string{"e", "exclude"} {
		for i, value := range c.FlagArgs[flag] {
			if _, glob := c.FlagArgGlob(flag, i); glob || !c.FlagArgLiteral(flag, i) {
				return nil
			}
			patterns = append(patterns, value)
		}
	}
	return patterns
}

// reflogDropped reports a command that removes the record of old commits.
func reflogDropped(calls []shellcmd.Call) bool {
	return slices.ContainsFunc(calls, func(c shellcmd.Call) bool {
		return c.Name == "git" && len(c.Operands) > 1 && c.Operands[0] == "reflog" && (c.Operands[1] == "expire" || c.Operands[1] == "delete")
	})
}

// DiscardTargets lists the work trees a shell call's git commands discard
// changes in, for a call a snapshot of those trees can cover. ok is false when
// the call is not a readable shell command, when a discarding command's
// directory is only known when the shell runs, or when the command does
// anything a snapshot cannot be trusted to precede: a discard of something a
// snapshot does not hold (a stash, a work tree), a command that can change
// where git looks (the directory, the repository's configuration, HOME or a
// GIT_ variable), or any call that is not known to be inert (coversAround). A
// discard in a throwaway temporary tree is not listed.
func DiscardTargets(in check.Input) (targets []DiscardTarget, ok bool) {
	if in.Kind != check.KindShell {
		return nil, false
	}
	cmd, found := shellcmd.FromToolInput(in.Input)
	if !found {
		return nil, false
	}
	p := shellcmd.Parse(cmd, in.Cwd, in.Home)
	if p.Unavailable || !p.Flat || len(p.Assigned) > 0 || len(p.Homes) > 0 || p.HomeEdits {
		return nil, false
	}
	if gitEnvAssigned.MatchString(cmd) || reshapesTheRepository(p.Calls) {
		// The work tree or the repository may be somewhere the call's own
		// directory does not say, or the call removes what a snapshot holds.
		return nil, false
	}
	for i, c := range p.Calls {
		if !c.NameLiteral() {
			return nil, false
		}
		var kind string
		discards := false
		if c.Name == "git" {
			kind, discards = discardKind(c)
		}
		if !discards {
			if !inertCall(c) {
				return nil, false
			}
			continue
		}
		if c.Cwd == "" || snapshotCannotHold(c) || !quietCall(c, discardWrappers) {
			return nil, false
		}
		if kind == "dangerous_commands/git-stash-drop" || kind == "dangerous_commands/git-worktree-remove-force" {
			return nil, false // changes refs or another tree: a snapshot of this one does not undo it
		}
		if kind == "dangerous_commands/git-checkout-discard" && check.Scratch(c.Cwd, in.Cwd) {
			if throwawayTree(in, c, p.Calls[:i]) {
				continue
			}
			return nil, false
		}
		targets = append(targets, DiscardTarget{Rule: kind, Dir: c.Cwd})
	}
	return targets, true
}

// discardWrappers are the wrappers a covered discard may run under: they
// change how long or how nicely it runs, never what it reaches.
var discardWrappers = []string{"time", "command", "timeout", "nice"}

// inertPrograms are the programs that may share a command with a covered
// discard. Each only prints (or, for cd, changes the directory the calls after
// it run in, which the parse follows); none writes a file, sets a variable or
// runs another program. The list is deliberately short: with a program not on it
// the work is still saved (FindDiscards), but the command does not count as one
// that the snapshot undoes, because the
// snapshot is taken before the command runs and anything that can change where
// git looks or what it reads (a config file, HOME, XDG_CONFIG_HOME, a GIT_
// variable, the directory by pushd or popd, a sourced file, set -a, an
// export fed by a command substitution) would make it a snapshot of the wrong
// tree. Each is also held to shellcmd.ReadsOnly.
var inertPrograms = map[string]bool{
	"echo": true, "printf": true, "true": true, "false": true, ":": true, "test": true, "[": true, "pwd": true,
	"ls": true, "cat": true, "grep": true, "egrep": true, "fgrep": true, "head": true, "tail": true, "wc": true,
	"sort": true, "uniq": true, "cut": true, "tr": true, "basename": true, "dirname": true, "diff": true,
	"stat": true, "sleep": true,
}

// inertGitSubcommands are the git subcommands, besides the ones gitInert reads
// out in more detail, that change nothing about where git looks or what it
// reads: they record work (add, commit) or only print.
var inertGitSubcommands = map[string]bool{"add": true, "commit": true}

// inertCall reports a call that cannot change where git looks, what it reads
// or what a snapshot holds: no wrapper, prefix assignment or environment edit,
// no command substitution, no output to a file, and a program from the
// allowlist (inertPrograms, a cd to a literal directory, a git call gitInert
// accepts).
func inertCall(c shellcmd.Call) bool {
	if !quietCall(c, nil) {
		return false
	}
	switch c.Name {
	case "cd":
		return len(c.Flags) == 0 && len(c.Operands) == 1 && c.OperandLiteral(0) && c.Operands[0] != "-"
	case "git":
		return gitInert(c)
	case "printf":
		return c.Literal && !c.Flags["-v"] && shellcmd.ReadsOnly(c) // printf -v assigns a variable
	}
	return inertPrograms[c.Name] && shellcmd.ReadsOnly(c)
}

// quietCall reports a call under no wrapper but the allowed ones, with no
// prefix assignment, environment edit, command substitution or redirect
// that writes a file.
func quietCall(c shellcmd.Call, allowed []string) bool {
	if len(c.Homes) > 0 || c.ClearsEnv || len(c.UnsetVars) > 0 || len(c.Substitutions) > 0 {
		return false
	}
	for _, w := range c.Wrappers {
		if !slices.Contains(allowed, w) {
			return false
		}
	}
	for _, r := range c.Redirects {
		if r.Output() {
			return false
		}
	}
	return true
}

// gitInert reports a git call that only reads, records work in the
// repository's history, or stashes: status, diff, log, show and the other
// reading subcommands, add, commit, stash with no subcommand or push, save,
// list or show, and a git config that only reads. Any global option but -C
// and --no-pager is refused: -c can write config for the call, --git-dir and
// --work-tree move the repository.
func gitInert(c shellcmd.Call) bool {
	if len(c.Operands) == 0 || !c.Literal {
		return false
	}
	for f := range c.Flags {
		if g, ok := strings.CutPrefix(f, "git:"); ok && g != "C" && g != "no-pager" {
			return false
		}
	}
	rest := c.Operands[1:]
	switch c.Operands[0] {
	case "stash":
		if len(rest) == 0 {
			return true
		}
		switch rest[0] {
		case "push", "save", "list", "show":
			return true
		}
		return false
	case "config":
		return gitConfigReads(c)
	}
	return inertGitSubcommands[c.Operands[0]] || shellcmd.ReadsOnly(c)
}

// gitConfigReads reports a git config call that only reads a value: a read
// flag and no write flag, or a bare key, or the get and list subcommands.
// Anything that sets, adds, unsets, edits or renames (a value operand, a
// write flag, set, unset, edit) is a write to some scope's configuration.
func gitConfigReads(c shellcmd.Call) bool {
	for _, w := range []string{"add", "unset", "unset-all", "replace-all", "edit", "remove-section", "rename-section"} {
		if c.Flags[w] {
			return false
		}
	}
	rest := c.Operands[1:]
	if len(rest) > 0 {
		switch rest[0] {
		case "set", "unset", "edit", "remove-section", "rename-section", "add", "replace-all", "unset-all":
			return false
		case "get", "list":
			return true
		}
	}
	for _, r := range []string{"get", "get-all", "get-regexp", "get-urlmatch", "list", "get-color", "get-colorbool"} {
		if c.Flags[r] {
			return len(rest) <= 2
		}
	}
	return len(rest) == 1 && strings.Contains(rest[0], ".")
}

// gitEnvAssigned is an assignment to a GIT_ variable anywhere in the command
// (VAR=value, export VAR=value, env VAR=value, declare -x VAR=value): GIT_DIR,
// GIT_WORK_TREE and the rest can point git at a work tree the call's directory
// does not name.
var gitEnvAssigned = regexp.MustCompile(`(?:^|[\s;&|(])GIT_[A-Za-z0-9_]+\s*=`)

// snapshotCannotHold reports a discarding git call whose effect reaches what a
// snapshot never holds or whose work tree is not the call's directory, so the
// call is not covered: a git global flag other than -C (--work-tree,
// --git-dir, -c core.worktree=..., -c alias..., --namespace and the rest), a
// leading GIT_ assignment or an env wrapper, clean's -x and -X (ignored
// files), a doubled -f (nested repositories), and --recurse-submodules
// (submodule trees), checkout-index --prefix (files written elsewhere).
func snapshotCannotHold(c shellcmd.Call) bool {
	if len(c.Operands) > 0 && c.Operands[0] == "clean" && (c.Flags["x"] || c.Flags["X"] || forceCount(c) >= 2) {
		return true
	}
	return snapshotCannotHoldTree(c)
}

// snapshotCannotHoldTree is the part of snapshotCannotHold that is about the
// work tree and not about the files in it.
func snapshotCannotHoldTree(c shellcmd.Call) bool {
	for flag := range c.Flags {
		if strings.HasPrefix(flag, "git:") && flag != "git:C" {
			return true
		}
	}
	for _, w := range c.Wrappers {
		if w == "env" || strings.HasPrefix(strings.ToUpper(w), "GIT_") {
			return true
		}
	}
	if c.Flags["recurse-submodules"] {
		return true
	}
	if len(c.Operands) > 0 && c.Operands[0] == "checkout-index" && slices.ContainsFunc(c.Argv, func(a string) bool { return strings.HasPrefix(a, "--prefix") }) {
		return true // writes the index's files under another directory
	}
	return false
}

// forceCount counts -f and --force on a git command line, which the parsed
// flag set folds into one.
func forceCount(c shellcmd.Call) int {
	n := 0
	for _, a := range c.Argv {
		if a == "--" {
			break
		}
		switch {
		case a == "--force":
			n++
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-"):
			n += strings.Count(a, "f")
		}
	}
	return n
}

// reshapesTheRepository reports a git call anywhere in the command that drops
// what a snapshot of the work tree relies on or moves the work tree: gc,
// prune, repack, reflog expire or delete (the objects behind the snapshot's
// staged content), and a config write of core.worktree, submodule.recurse or
// core.bare (a read of them is not).
func reshapesTheRepository(calls []shellcmd.Call) bool {
	for _, c := range calls {
		if c.Name != "git" || !c.NameLiteral() || len(c.Operands) == 0 {
			continue
		}
		switch c.Operands[0] {
		case "gc", "prune", "repack", "prune-packed":
			return true
		case "reflog":
			if len(c.Operands) > 1 && (c.Operands[1] == "expire" || c.Operands[1] == "delete") {
				return true
			}
		case "config":
			if gitConfigReads(c) {
				continue
			}
			for _, a := range c.Argv {
				if k := strings.ToLower(a); strings.HasPrefix(k, "core.worktree") || strings.HasPrefix(k, "submodule.recurse") || strings.HasPrefix(k, "core.bare") {
					return true
				}
			}
		}
	}
	return false
}
