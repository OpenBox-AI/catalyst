package shellcmd

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// WholeEffect is what a call does to the files of this computer, when the
// call shows all of it. ok is false for everything that is not recognised: a
// program, an option, an operand or a wrapper that these tables do not name.
// They name only calls that run no other program from the command line, send
// nothing, and lose nothing apart from the returned changes. A form that is missing here is not known, so leave it out
// when in doubt.
func WholeEffect(c Call) (changes []check.FileChange, ok bool) {
	ok = c.NameLiteral() && !strings.ContainsAny(c.Argv[0], `/\`) && !c.InputScript &&
		!slices.ContainsFunc(c.Wrappers, func(w string) bool { return !plainWrapper(w) }) &&
		!slices.ContainsFunc(c.Redirects, oddRedirect)
	c.Wrappers = nil
	add := func(e EffectResult) (kept bool) {
		for _, change := range e.Changes {
			if change.Coverage != check.CoverageUnavailable {
				changes = append(changes, change)
				kept = kept || change.Op != check.OpRename
			}
		}
		ok = ok && e.Kind != EffectUnknown
		return kept
	}
	add(CallEffect(Call{Argv: []string{"true"}, Name: "true", Cwd: c.Cwd, Redirects: c.Redirects}))
	switch {
	case !knownForm(c):
		ok = false
	case c.Name == "mkdir" || c.Name == "touch" || c.Name == "cd" || c.Name == "pushd" || c.Name == "popd":
		// None of them changes the content of a file that exists.
		return changes, ok
	}
	bare := c
	// A script on the input belongs to the program, not to the redirects.
	bare.Redirects = slices.DeleteFunc(slices.Clone(c.Redirects), Redirect.Output)
	kept := add(CallEffect(bare))
	if moves := c.Name == "mv" || c.Name == "git" && len(c.Operands) > 0 && c.Operands[0] == "mv"; moves && !kept {
		return changes, false // a move to a device
	}
	return changes, ok
}

// DisplayVar reports a variable that only changes how a program prints or
// what it builds for. Any other can change what runs, where it connects or
// what it loads.
func DisplayVar(name string) bool { return inertVars[name] || strings.HasPrefix(name, "LC_") }

func plainWrapper(w string) bool {
	name, assigns := strings.CutSuffix(w, "=")
	return assigns && DisplayVar(name) || !changesProgram(w) || slices.Contains([]string{"time", "nice", "timeout", "command", "builtin", "noglob"}, w)
}

// oddRedirect reports a redirect that may do more than read or write a file:
// a device (Bash connects to the host in /dev/tcp/host/port), an input that
// cannot be read, or a descriptor kept in a variable.
func oddRedirect(r Redirect) bool {
	if strings.HasPrefix(r.Fd, "{") {
		return true
	}
	if strings.HasPrefix(r.Op, "<<") {
		return false
	}
	return !r.Literal || strings.HasPrefix(r.Target, "/dev/") && !ignoredDevice(r.Target)
}

// form is one recognised way to call a program: its options, the option that
// makes the form (one of need), and its operands.
type form struct {
	options  *flagTable
	need     string
	operands func([]string) bool
}

func anyOperands([]string) bool { return true }

func names(from, to int) func([]string) bool {
	return func(ops []string) bool {
		return len(ops) >= from && len(ops) <= to && !slices.ContainsFunc(ops, func(o string) bool { return !plainName.MatchString(o) })
	}
}

func startsWith(first ...string) func([]string) bool {
	return func(ops []string) bool { return len(ops) == 0 || slices.Contains(first, ops[0]) }
}

var (
	// plainName is a branch, a tag, a commit or a remote. It is no address,
	// no forced refspec and no path that starts at a folder.
	plainName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./@~^-]*$`)
)

// writingForms are the programs other than git that write what CallEffect
// reads.
var writingForms = map[string]form{
	"mkdir":  {newTable("p v m", "parents=p verbose=v mode=m", "m"), "", anyOperands},
	"touch":  {newTable("a m c", "no-create=c", ""), "", anyOperands},
	"tee":    {newTable("a i p", "append=a", ""), "", anyOperands},
	"rm":     {newTable("r R=r f i I v d", "recursive=r force=f verbose=v dir=d", ""), "", anyOperands},
	"rmdir":  {newTable("p v", "parents=p verbose=v", ""), "", anyOperands},
	"cp":     {newTable("r R=r a f i n p v L P H", "recursive=r archive=a force=f interactive=i no-clobber=n verbose=v", ""), "", anyOperands},
	"mv":     {newTable("f i n v", "force=f interactive=i no-clobber=n verbose=v", ""), "", anyOperands},
	"chmod":  {newTable("R=r f v h", "recursive=r verbose=v", "").withModeOperands(), "", plainMode},
	"mktemp": {newTable("d q", "directory=d quiet=q", ""), "", anyOperands},
}

// plainSed reports a sed that only prints lines by their numbers. A sed script
// is a program: it can write files and, in some versions, run commands.
func plainSed(c Call) bool {
	return c.Literal && len(c.Argv) > 2 && c.Argv[1] == "-n" && printsLines.MatchString(c.Argv[2]) &&
		!slices.ContainsFunc(c.Argv[3:], func(a string) bool { return strings.HasPrefix(a, "-") })
}

var printsLines = regexp.MustCompile(`^[0-9]+(?:,(?:[0-9]+|\$))?p$`)

// plainMode reports a mode that adds no right to write for others, and no
// right to run as the owner or the group.
func plainMode(ops []string) bool { return len(ops) > 1 && modeWithoutRisk.MatchString(ops[0]) }

var modeWithoutRisk = regexp.MustCompile(`^(?:0?[0-7][0145][0145]|[ugoa]*[+-][rx]+|u[+=-][rwx]+|[go]+-[rwx]+)$`)

// gitForms are the git calls that lose nothing and reach only a remote that
// is already set up. A switch to work that exists is not one of them: it
// overwrites an ignored file without a word. Work that they put aside keeps a name.
var gitForms = map[string][]form{
	"add": {{newTable("A=all u=update v N n f", "all update force=f verbose=v dry-run=n intent-to-add=N", ""), "", anyOperands}},
	"commit": {{newTable("m=message a=all q v s=signoff", "message all quiet=q verbose=v signoff allow-empty dry-run", "message"),
		"", anyOperands}},
	"stash": {{newTable("u=include-untracked a=all k=keep-index m=message q", "include-untracked all keep-index message quiet=q", "message"),
		"", startsWith("push")}},
	"switch":   {{newTable("c=create q", "create quiet=q", "create"), "create", names(0, 0)}},
	"checkout": {{newTable("b=create q", "quiet=q", "create"), "create", names(0, 0)}},
	"restore":  {{newTable("S=staged q", "staged quiet=q", ""), "staged", anyOperands}},
	"reset":    {{newTable("q", "quiet=q", ""), "", startsWith("HEAD")}},
	"clean":    {{newTable("n=dry-run d x X f q e=exclude", "dry-run force=f quiet=q exclude", "exclude"), "dry-run", anyOperands}},
	"rm":       {{newTable("r q f n=dry-run", "cached dry-run quiet=q", ""), "cached dry-run", anyOperands}},
	"mv":       {{newTable("k v n", "verbose=v dry-run=n", ""), "", anyOperands}},
	"branch": {
		{newTable("a=all r=remotes l=list v q", "all remotes list verbose=v quiet=q show-current merged no-merged contains no-contains sort format color no-color column no-column",
			"sort format"), "list merged no-merged contains no-contains", anyOperands},
		{newTable("a=all r=remotes v q", "all remotes verbose=v quiet=q show-current sort format color no-color", "sort format"), "", names(0, 0)},
		{newTable("q", "quiet=q no-track", ""), "", names(1, 2)},
	},
	"tag": {
		{newTable("l=list n", "list sort format contains merged", "sort format"), "list n", anyOperands},
		{newTable("a=annotate m=message", "annotate message", "message"), "", names(0, 2)},
	},
	"fetch":    {{newTable("a=all v q t=tags", "all verbose=v quiet=q tags", ""), "", names(0, 20)}},
	"worktree": {{newTable("v", "porcelain verbose=v", ""), "", func(ops []string) bool { return len(ops) == 1 && ops[0] == "list" }}},
	"config": {
		{newTable("l=list", "list get get-all global local system show-origin show-scope", ""), "list get get-all", names(0, 1)},
		{newTable("", "global local system show-origin show-scope", ""), "", func(ops []string) bool {
			return len(ops) == 1 && (ops[0] == "list" || strings.Contains(ops[0], ".")) || len(ops) == 2 && ops[0] == "get"
		}},
	},
}

// gitUnlisted are the options that make a reading git command write a file,
// change a setting or run a program. Git takes a prefix of a long option.
var gitUnlisted = []string{"output", "open-files-in-pager", "ext-diff", "textconv", "filters", "exec", "help"}

// knownForm reports a call that one of the tables names.
func knownForm(c Call) bool {
	switch {
	case c.Name == "cd" || c.Name == "pushd" || c.Name == "popd":
		return true
	case parsedHeredocScript(c):
		return len(c.Argv) == 1 // its calls are read on their own
	case c.Name == "git":
		return knownGit(c)
	case c.Name == "find":
		return c.Literal && findWords(c.Argv[1:])
	case c.Name == "sed":
		return plainSed(c)
	case slices.Contains([]string{"awk", "gawk", "mawk", "nawk", "curl", "wget"}, c.Name) || baseInterpreter(c.Name) != "":
		// Their argument is a program, or an address that can carry data.
		return false
	case c.Name == "chmod":
		f := writingForms["chmod"]
		return c.Literal && f.matches(reread(c, f.options))
	case ReadsOnly(c):
		return readsWhateverItsOptions(c)
	}
	f, ok := writingForms[c.Name]
	return ok && c.Literal && f.matches(reread(c, f.options))
}

func (f form) matches(r Call) bool {
	listed := slices.Concat(slices.Collect(maps.Values(f.options.short)), slices.Collect(maps.Values(f.options.long)))
	for flag := range r.Flags {
		if flag != "--" && !slices.Contains(listed, flag) {
			return false
		}
	}
	return (f.need == "" || slices.ContainsFunc(strings.Fields(f.need), func(n string) bool { return r.Flags[n] })) && f.operands(r.Operands)
}

func knownGit(c Call) bool {
	if !c.Literal || len(c.Operands) == 0 {
		return false
	}
	for flag := range c.Flags {
		if g, global := strings.CutPrefix(flag, "git:"); global && g != "no-pager" {
			return false
		}
	}
	sub, from := c.Operands[0], c.opIdx[0]+1
	words := c.Argv[from:]
	if forms, ok := gitForms[sub]; ok {
		lit := slices.Repeat([]bool{true}, len(words))
		if slices.ContainsFunc(forms, func(f form) bool { return f.matches(rereadWords(c, f.options, words, lit)) }) {
			return true
		}
		if sub != "stash" {
			return false
		}
	}
	return ReadsOnly(c) && !slices.ContainsFunc(words, func(w string) bool {
		name, _, _ := strings.Cut(strings.TrimPrefix(w, "--"), "=")
		return strings.HasPrefix(w, "--") && name != "" && slices.ContainsFunc(gitUnlisted, func(u string) bool {
			return strings.HasPrefix(u, name) || strings.HasPrefix(name, u)
		})
	})
}

// findWords reports a find whose every option and action is listed. CallEffect
// reads what -exec runs, and knows only a remove.
func findWords(words []string) bool {
	command := false
	for _, w := range words {
		switch {
		case command:
			command = w != ";" && w != "+"
		case slices.Contains([]string{"-exec", "-execdir"}, w):
			command = true
		case strings.HasPrefix(w, "-") && !findOptions[w] && !findNumber.MatchString(w):
			return false
		}
	}
	return true
}

var (
	findNumber  = regexp.MustCompile(`^-[0-9]+[A-Za-z]?$`)
	findOptions = func() map[string]bool {
		out := map[string]bool{}
		for _, o := range strings.Fields("H L P E x d s name iname path ipath wholename regex iregex regextype type maxdepth mindepth size mtime mmin ctime cmin atime amin " +
			"newer newermt empty not o or a and print print0 prune perm user group links inum xdev mount depth follow delete printf quit true false readable writable executable ls") {
			out["-"+o] = true
		}
		return out
	}()
)

// readsWhateverItsOptions takes a call that ReadsOnly accepts and leaves out
// the programs that have an option which runs a program or writes a file.
func readsWhateverItsOptions(c Call) bool {
	options := func(words ...string) bool {
		return !slices.ContainsFunc(c.Argv[1:], func(a string) bool {
			return strings.HasPrefix(a, "-") && !slices.Contains(words, a)
		})
	}
	switch c.Name {
	case "file":
		return c.Literal && options("-b", "-i", "-I", "-L", "-h", "--brief", "--mime", "--mime-type")
	case "lsof":
		// -D writes a cache of devices.
		return c.Literal && !slices.ContainsFunc(c.Argv[1:], func(a string) bool { return strings.HasPrefix(a, "-") && strings.ContainsRune(a, 'D') })
	case "rg":
		return !slices.ContainsFunc(c.Argv[1:], func(a string) bool {
			return strings.HasPrefix(a, "--hostname-bin") || strings.HasPrefix(a, "--search-zip") ||
				strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsRune(a, 'z')
		})
	}
	return true
}
