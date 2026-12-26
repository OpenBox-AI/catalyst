package shellcmd

import (
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// EffectKind is what a shell command does to files, as far as this package
// reads it. The kinds are ordered: a command is the highest kind of any of
// its calls.
type EffectKind uint8

const (
	// EffectReadsOnly is a command whose every program is known to write no
	// file, with its output going only to the terminal, a pipe or a device.
	EffectReadsOnly EffectKind = iota
	// EffectWrites is a command whose every program's writes the model
	// reads: Changes lists each one. It may list none, for a modelled
	// program whose only effects are outside the files it names (git
	// commit's repository, a network call, sed without -i whose script may
	// write).
	EffectWrites
	// EffectUnknown is a command with a call whose writes cannot be told:
	// a program the model knows nothing of, one whose name cannot be read,
	// inline code other than Python whose every write it reads, eval, a script read from a pipe or a file, or a write
	// whose destination cannot be read.
	EffectUnknown
)

// Reasons an Unknown effect carries, beyond Parsed.Reason.
const (
	ReasonProgram     = "a program whose writes are not modelled"
	ReasonName        = "a program whose name cannot be read"
	ReasonPath        = "a program named by its path"
	ReasonWrapped     = "a read-only program under a wrapper that may change what runs or write a file of its own"
	ReasonInline      = "an interpreter running inline code"
	ReasonStdinScript = "a shell or interpreter running a script read from its input"
	ReasonDestination = "a write whose destination cannot be read"
	ReasonPatch       = "a patch whose files are named inside it"
	ReasonDescriptor  = "output to a descriptor opened elsewhere"
)

// EffectResult is a shell command's effect on files.
//
// Changes are the command's writes in the order its calls run, each call's
// output redirects first (one change per redirect Redirect.Output reports,
// in Redirects order) and then its program's own. A write the model reads
// is path_only: its body is not known here. A write whose destination or
// files cannot be read (a non-literal word, a relative path after a cd the
// parser cannot follow, a patch, a script read from input, a command that
// does not parse) is a change with Coverage unavailable and no path. A
// write to a glob is a Possible change at the directory its matches lie in
// (Call.Glob), never at the pattern's text. An
// Unknown effect with no unavailable change is a program the model knows
// nothing of: its writes are unknown, but every word of it was read.
type EffectResult struct {
	Kind    EffectKind
	Changes []check.FileChange
	// Reason says why Kind is EffectUnknown: the first cause.
	Reason string
}

// Unreadable reports an effect with a write whose destination or files
// could not be read.
func (e EffectResult) Unreadable() bool {
	for _, c := range e.Changes {
		if c.Coverage == check.CoverageUnavailable {
			return true
		}
	}
	return false
}

// Effect is the effect of the parsed command: ReadsOnly when every call
// only reads, Unknown when any call's writes cannot be told, Writes
// otherwise. A parse that is unavailable is Unknown with one unavailable
// change.
func Effect(p Parsed) EffectResult {
	if p.Unavailable {
		var e EffectResult
		e.unreadable(p.Reason)
		return e
	}
	var e EffectResult
	for _, c := range p.CallsByDirectory {
		e.add(CallEffect(c))
	}
	return e
}

// CallEffect is one call's effect: its output redirects, then its program.
func CallEffect(c Call) EffectResult {
	var e EffectResult
	for _, r := range c.Redirects {
		switch {
		case !r.Output():
			if dupsDescriptor(r) {
				e.unknown(ReasonDescriptor)
			}
		case !r.Literal:
			e.unreadable(ReasonDestination)
		default:
			fc, ok := wordChange(c, r.Target, r.GlobDir, r.Glob, check.OpWrite)
			if !ok {
				e.unreadable(ReasonDestination)
				continue
			}
			e.write(fc)
		}
	}
	e.program(c)
	return e
}

// program adds the effect of the call's own program.
func (e *EffectResult) program(c Call) {
	switch {
	case len(c.Argv) == 0, c.Name == "cd", c.Name == "pushd", c.Name == "popd":
		return
	case !c.NameLiteral():
		e.unknown(ReasonName)
		return
	case stdinScript(c):
		e.unreadable(ReasonStdinScript)
		return
	case parsedHeredocScript(c), ReadsOnly(c):
		return
	case c.Name == "mktemp" && len(c.Wrappers) == 0:
		e.mktemp(c)
		return
	}
	got, ok := callWrites(c)
	switch {
	case ok:
		for _, fc := range got {
			if !ignoredDevice(fc.Path) { // curl -o /dev/null discards, as a redirect there does
				e.write(fc)
			}
		}
	case modelled[c.Name] || isPowerShell(c.Name):
		reason := ReasonDestination
		if c.Name == "patch" || (c.Name == "git" && len(c.Operands) > 0 && (c.Operands[0] == "apply" || c.Operands[0] == "am")) {
			reason = ReasonPatch
		}
		e.unreadable(reason)
	}
	switch {
	case strings.Contains(c.Argv[0], "/"):
		e.unknown(ReasonPath)
	case modelled[c.Name] && runsUnreadCode(c):
		e.unknown(ReasonInline)
	case modelled[c.Name]:
		e.raise(EffectWrites)
	case readOnlyPrograms[c.Name]:
		e.unknown(ReasonWrapped)
	case inlineScript(c) && ok:
		// Inline Python whose every write was read: those are its writes.
		e.raise(EffectWrites)
	case inlineScript(c):
		e.unknown(ReasonInline)
	default:
		e.unknown(ReasonProgram)
	}
}

// mktemp creates one file or directory. With no template, or under -t, -p
// or --tmpdir, it is in the temporary directory, outside every file the
// command names: no change. A template with a directory part (or a bare
// one, which is relative to the working directory) is a write there. A
// word or flag that cannot be read is a destination that cannot be read.
func (e *EffectResult) mktemp(c Call) {
	e.raise(EffectWrites)
	if !c.Literal {
		e.unreadable(ReasonDestination)
		return
	}
	underTmp := false
	var template string
	for i := 1; i < len(c.Argv); i++ {
		switch a := c.Argv[i]; {
		case a == "-t" || a == "-p" || strings.HasPrefix(a, "--tmpdir"):
			underTmp = true
			if (a == "-t" || a == "-p") && i+1 < len(c.Argv) {
				i++
			}
		case a == "-d" || a == "-q" || a == "-u" || a == "--directory" || a == "--quiet" || a == "--dry-run" || strings.HasPrefix(a, "--suffix="):
		case strings.HasPrefix(a, "-"):
			e.unreadable(ReasonDestination)
			return
		default:
			template = a
		}
	}
	if template == "" || underTmp {
		return
	}
	if fc, ok := change(c, template, check.OpWrite); ok {
		e.write(fc)
	} else {
		e.unreadable(ReasonDestination)
	}
}

func (e *EffectResult) raise(k EffectKind) {
	if k > e.Kind {
		e.Kind = k
	}
}

func (e *EffectResult) write(fc check.FileChange) {
	e.raise(EffectWrites)
	e.Changes = append(e.Changes, fc)
}

func (e *EffectResult) unknown(reason string) {
	e.raise(EffectUnknown)
	if e.Reason == "" {
		e.Reason = reason
	}
}

func (e *EffectResult) unreadable(reason string) {
	e.unknown(reason)
	e.Changes = append(e.Changes, check.FileChange{Op: check.OpWrite, Coverage: check.CoverageUnavailable})
}

func (e *EffectResult) add(o EffectResult) {
	e.raise(o.Kind)
	e.Changes = append(e.Changes, o.Changes...)
	if e.Reason == "" {
		e.Reason = o.Reason
	}
}

// Output reports a redirect that writes a file: an output redirect to
// anything but a device that only shows or discards what it gets.
func (r Redirect) Output() bool {
	return writeRedirect(r) && !(r.Literal && ignoredDevice(r.Target))
}

// dupsDescriptor reports output sent to a descriptor other than standard
// output and error (>&3, > /dev/fd/3): one opened elsewhere, maybe on a
// file.
func dupsDescriptor(r Redirect) bool {
	if !strings.HasPrefix(r.Op, ">") && r.Op != "&>" && r.Op != "&>>" {
		return false
	}
	fd, isPath := strings.CutPrefix(r.Target, "/dev/fd/")
	if !isPath {
		if r.Op != ">&" {
			return false
		}
		fd = r.Target
	}
	return fd != "" && strings.Trim(fd, "0123456789") == "" && fd != "1" && fd != "2"
}

// stdinScript reports a shell or interpreter whose program comes from
// outside the command: a pipe (cat x | sh, curl … | bash), a file on its
// input (sh < x) or a here-document the parser cannot read.
func stdinScript(c Call) bool {
	if !ReadsScriptFromStdin(c) {
		return false
	}
	if c.PipeFrom != nil {
		return true
	}
	for _, r := range c.Redirects {
		switch {
		case r.Op == "<" && (r.Fd == "" || r.Fd == "0"):
			return true
		case (r.Op == "<<" || r.Op == "<<-") && !r.Literal:
			return true
		}
	}
	return false
}

// parsedHeredocScript reports a shell fed a literal here-document: Parse
// reads the script as calls of their own.
func parsedHeredocScript(c Call) bool {
	return isShell(c.Name) && len(c.Operands) == 0 && hasHeredoc(&c) && c.Heredoc != ""
}

// ReadsOnly reports a program that, by the read-only table and its rules,
// writes no file of its own whatever its output redirects say: a program of
// readOnlyPrograms, a reading git subcommand, a sed without -i whose script
// cannot write, a sort without an output file or a uniq without an output
// operand. printf with -v and test with -v are not: printf -v sets a
// variable (PATH, say), and test -v evaluates a subscript in the name it is
// given (a[$(cmd)]). It is named by its bare name, under no wrapper or prefix
// assignment beyond a script the parser read (bash -c, sh <<, eval): a
// wrapper may write a file of its own (nohup.out) or swap the program
// (PATH=, LD_PRELOAD=, env). A program whose flags can name an output must
// have every word literal, since one word may expand to several.
func ReadsOnly(c Call) bool {
	if !c.NameLiteral() || strings.Contains(c.Argv[0], "/") || slices.ContainsFunc(c.Wrappers, changesProgram) {
		return false
	}
	switch c.Name {
	case "sort":
		// -o and --output write the result; --compress-program runs a
		// program. A long option may be abbreviated.
		for _, a := range c.Argv[1:] {
			if strings.HasPrefix(a, "--o") || strings.HasPrefix(a, "--co") ||
				(strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsRune(a, 'o')) {
				return false
			}
		}
		return c.Literal
	case "uniq":
		// A second operand is the file uniq writes.
		return c.Literal && len(c.Operands) <= 1
	case "git":
		return c.Literal && gitReadsOnly(c)
	case "sed":
		return c.Literal && sedReadsOnly(c)
	case "find":
		// Only its actions write or run: -delete, -exec and -ok, -fprint.
		return c.Literal && !c.Flags["delete"] && !c.Flags["exec"] && !c.Flags["fprint"]
	case "rg":
		// --pre and --pre-glob run a program on each file.
		return c.Literal && !slices.ContainsFunc(c.Argv[1:], func(a string) bool { return strings.HasPrefix(a, "--pre") })
	case "defaults":
		return c.Literal && len(c.Operands) > 0 && slices.Contains([]string{"read", "read-type", "domains", "find"}, c.Operands[0])
	case "launchctl":
		return c.Literal && len(c.Operands) > 0 && slices.Contains([]string{"list", "print", "print-disabled", "blame", "version", "help", "getenv", "managername", "managerpid", "manageruid"}, c.Operands[0])
	case "command":
		// command -v and -V only say what a name runs; command NAME runs it.
		return c.Literal && len(c.Argv) > 2 && (c.Argv[1] == "-v" || c.Argv[1] == "-V")
	case "set":
		// Error, trace and pipeline options only: -a, -o history, --
		// and positional words change what later commands see.
		return c.Literal && len(c.Argv) > 1 && !slices.ContainsFunc(c.Argv[1:], func(a string) bool { return !setOption.MatchString(a) })
	case "printf":
		return len(c.Argv) < 2 || !printfAssigns(c.Argv[1], !c.nonLit[1])
	case "test", "[":
		return !testEvaluatesName(c)
	}
	return readOnlyPrograms[c.Name]
}

// printfAssigns reports a printf whose first argument is, or may be, the
// -v option that stores the output in a variable instead of printing it.
func printfAssigns(first string, literal bool) bool {
	return !literal || strings.HasPrefix(first, "-v")
}

// testEvaluatesName reports a test or [ that may take a variable name with
// a subscript, which Bash evaluates (and a[$(cmd)] runs cmd): a -v, or a
// word that cannot be read and may be one, followed by a word that cannot
// be read or that holds a [.
func testEvaluatesName(c Call) bool {
	for i := 1; i+1 < len(c.Argv); i++ {
		if (c.nonLit[i] || c.Argv[i] == "-v" || c.Argv[i] == "-R") && (c.nonLit[i+1] || strings.Contains(c.Argv[i+1], "[")) {
			return true
		}
	}
	return false
}

// setOption is a set word that only changes how the shell reports errors
// and traces: -e, -u, -x, -v, -C (clustered, on or off), -o or +o, and the
// long names of those options.
var setOption = regexp.MustCompile(`^(?:[-+][euxvCo]+|pipefail|errexit|nounset|xtrace|verbose|noclobber)$`)

// ListsOnly reports a read-only call (ReadsOnly) whose program shows only
// names and metadata of what it names, never a file's contents: ls, stat,
// test, du, the path utilities, and find with no action beyond printing
// names. Its words are paths it looks at, not text it reads out.
func ListsOnly(c Call) bool {
	if !ReadsOnly(c) || !listingPrograms[c.Name] {
		return false
	}
	if c.Name == "find" {
		return !slices.ContainsFunc(c.Argv[1:], func(a string) bool { return findActions[a] })
	}
	return true
}

var (
	// listingPrograms show names and metadata only.
	listingPrograms = map[string]bool{
		"ls": true, "stat": true, "test": true, "[": true, "du": true, "find": true,
		"basename": true, "dirname": true, "realpath": true, "readlink": true, "pwd": true,
	}
	// findActions are find's actions that do more than print names: run a
	// program, delete, or write a listing to a file.
	findActions = map[string]bool{
		"-exec": true, "-execdir": true, "-ok": true, "-okdir": true, "-delete": true,
		"-fprint": true, "-fprint0": true, "-fprintf": true, "-fls": true,
	}
)

// changesProgram reports a wrapper that is more than a script the parser
// read: one that may change what runs or write a file of its own.
func changesProgram(w string) bool {
	return w != "eval" && !strings.HasSuffix(w, " -c") && !strings.HasSuffix(w, " <<")
}

// gitReadsOnly reports a git subcommand that only reads: one of
// gitReadOnly, a branch, stash or remote that only lists, with no global
// option that runs or configures something (-c, --exec-path) and no flag
// that writes output to a file or runs a pager program.
func gitReadsOnly(c Call) bool {
	if len(c.Argv) > 1 {
		p := GitInvocation(c.Argv[1:])
		if p.Verb != "" && (p.Output || p.Helper || p.Index || p.Worktree || p.Network) {
			return false
		}
	}
	if len(c.Operands) == 0 {
		return false
	}
	for f := range c.Flags {
		if g, ok := strings.CutPrefix(f, "git:"); ok {
			if !gitReadGlobals[g] {
				return false
			}
			continue
		}
		if strings.HasPrefix(f, "output") || f == "open-files-in-pager" || (f == "O" && c.Operands[0] == "grep") {
			return false
		}
	}
	sub, rest := c.Operands[0], c.Operands[1:]
	switch sub {
	case "branch":
		for _, f := range []string{"delete", "D", "force", "move", "M", "copy", "C", "u", "set-upstream-to", "unset-upstream", "edit-description", "t", "track"} {
			if c.Flags[f] {
				return false
			}
		}
		return len(rest) == 0 || c.Flags["list"]
	case "stash":
		return len(rest) > 0 && (rest[0] == "list" || rest[0] == "show")
	case "remote":
		return len(rest) == 0 || rest[0] == "get-url"
	}
	return gitReadOnly[sub]
}

// sedReadsOnly reports a sed that edits nothing in place and whose script
// (sedScript) neither writes a file nor runs a command: a script read from
// a file (-f), or one sedScript cannot follow, is not known.
func sedReadsOnly(c Call) bool {
	script, literal, fromFile, from := sedParts(c)
	if c.Flags["i"] || fromFile || !literal || (len(c.FlagArgs["e"]) == 0 && from == 0) {
		return false
	}
	writes, _, runs, ok := sedScript(script)
	return ok && !runs && len(writes) == 0
}

// runsUnreadCode reports a modelled program running code this package does
// not read in full, so its writes beyond those callWrites lists are
// unknown: a sed script read from a file, or one that runs a command or
// cannot be followed (sedRunsUnread), an awk program read from a file or
// one that may write, pipe or run a command of its own (awkRunsUnread), and
// a find that runs a program other than a remove.
func runsUnreadCode(c Call) bool {
	switch c.Name {
	case "sed":
		return sedRunsUnread(c)
	case "awk", "gawk":
		return awkRunsUnread(c)
	case "find":
		// -exec and -ok run a program of their own; only a remove is read.
		return c.Flags["exec"] && !hasOnlyExecRm(c)
	}
	return false
}
