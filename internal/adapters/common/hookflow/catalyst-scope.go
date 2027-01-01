package hookflow

import (
	"context"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/assemble"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

const (
	outsideSubjectNote = "The action is outside the scope you confirmed for this rule."
	outsidePathsNote   = "The action neither reads nor changes a file this rule is limited to."
)

// ruleScopes is the use of rule scopes one evaluation runs with.
type ruleScopes struct {
	paths string // devconfig.ScopePathsOff, Silent or On
}

func currentRuleScopes() ruleScopes {
	return ruleScopes{paths: devconfig.RuleScopePaths()}
}

// scopeRelation is how an action stands to one part of a rule's subject.
// Only a proven mismatch may leave a rule out. Everything unread, partly
// read, linked or outside the checkout is unknown.
type scopeRelation uint8

const (
	scopeUnknown scopeRelation = iota
	scopeApplies
	scopeExcluded
)

// scopeTarget is one repository file an action touches, as a slash path
// relative to the checkout.
type scopeTarget struct {
	rel    string
	delete bool
	dir    bool // the file is a directory, so everything below it is touched
	id     string
}

// scopeFacts is what is proven of one action. A nil list with its known flag
// set means the action has no such effect.
type scopeFacts struct {
	changes, reads           []scopeTarget
	changesKnown, readsKnown bool
	// local is set when the action is proven to reach no other machine.
	local bool
	// shell is the shell command that runs in the repository at root, if any.
	// commands is false for a tool that may run one that cannot be read.
	shell     *shellcmd.Parsed
	root      string
	commands  bool
	inspector string // Single known program with no nested command.
	// empties is set when a file tool may leave a file with nothing in it.
	empties bool
}

// scopeFacts reads the action once per evaluation. ok is false when nothing
// about it can be proven, such as for an MCP tool, an agent or PowerShell.
func (c *catalystClasses) scopeFacts(f perCallFrame, inspection string) (scopeFacts, bool) {
	if !c.scopeRead {
		c.scopeRead = true
		c.scope, c.scopeOK = readScopeFacts(c.in, f, inspection)
		// A write that changes what a later command runs reaches further
		// than the file it names.
		c.scopeOK = c.scopeOK && c.runStateWrite(f) == ""
	}
	return c.scope, c.scopeOK
}

func readScopeFacts(in PerCallInput, f perCallFrame, inspection string) (scopeFacts, bool) {
	if runtime.GOOS == "windows" || in.Activity.ContentPrivate || f.native != nil || f.commandGap || f.external != nil || f.call.Root == "" || !filepath.IsAbs(in.Cwd) {
		return scopeFacts{}, false
	}
	switch {
	case nativeFileChange(in, f):
		targets, ok := changeTargets(f.call.Root, f.call.Changes)
		ok = ok && !climbs(in) && (in.Tool != "apply_patch" || plainPatch(in.Input))
		return scopeFacts{changes: targets, changesKnown: ok, reads: targets, readsKnown: ok, local: true, commands: true,
			empties: slices.ContainsFunc(f.call.Changes, addsNothing)}, true
	case nativeFileTool(in.Tool) && provablyReads(f, inspection):
		out := scopeFacts{changesKnown: true, local: true, commands: true}
		// A search names a folder or a pattern. Only a read names its file.
		if reads := literalReadPaths(in, f, ""); len(reads) > 0 && !climbs(in) {
			out.reads, out.readsKnown = readTargets(f.call.Root, reads)
		}
		return out, true
	}
	command, dir, ok := scopeCommand(in, f)
	if !ok {
		return scopeFacts{}, false
	}
	if facts, known := inspectionScope(in, f.call.Root, dir, command); known {
		return facts, true
	}
	home, _ := os.UserHomeDir()
	reading := provablyReads(f, inspection)
	p := shellcmd.Parse(command, dir, home)
	if !plainCommand(command, p) || writesConfigured(p) {
		return scopeFacts{}, false
	}
	if slices.ContainsFunc(p.Calls, func(c shellcmd.Call) bool { return c.Name == "git" }) && !gitQueryRunsNoProgram(f.call.Root) {
		return scopeFacts{}, false
	}
	out := scopeFacts{shell: &p, root: f.call.Root, commands: true}
	out.local = !slices.ContainsFunc(p.Calls, func(c shellcmd.Call) bool { return !localCall(c, f.call.Root) })
	if slices.ContainsFunc(p.Calls, func(c shellcmd.Call) bool { return !plainWriter(c, f.call.Root) }) {
		return out, true
	}
	if reading {
		out.changesKnown = true
		if reads := literalReadPaths(in, f, nativeShellCommand(in)); len(reads) > 0 && !climbs(in) {
			out.reads, out.readsKnown = readTargets(f.call.Root, reads)
		}
		return out, true
	}
	// Two readers follow the same command. Their targets are joined, and
	// what either cannot place leaves the whole action unknown.
	targets, ok := changeTargets(f.call.Root, f.call.Changes)
	effects, known := assemble.Changed(assemble.Call{Tool: in.Tool, Command: command, CWD: dir, Home: home})
	if !ok || !known {
		return out, true
	}
	for _, e := range effects {
		t, ok := placeTarget(f.call.Root, e.Path, e.Delete)
		if !ok {
			return out, true
		}
		t.dir = t.dir || e.Subtree
		targets = append(targets, t)
	}
	out.changes, out.changesKnown = targets, true
	return out, true
}

// scopeCommand is the command of a provider's own shell tool and the folder
// it runs in: the tool's working directory when it names one.
func scopeCommand(in PerCallInput, f perCallFrame) (command, dir string, ok bool) {
	if f.kind != constraints.CallCommand && len(f.call.Changes) == 0 || !providerShell(in.Scope.Provider, in.Tool) {
		return "", "", false
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(in.Input, &args) != nil {
		return "", "", false
	}
	// Each tool runs its own key. Any other key may change what runs, such
	// as the shell that Codex starts.
	key := "command"
	if in.Tool == "exec_command" {
		key = "cmd"
	}
	for name := range args {
		if name != key && !shellArguments[name] {
			return "", "", false
		}
	}
	dir = in.Cwd
	for _, key := range []string{"workdir", "cwd"} {
		if raw, found := args[key]; found {
			var v string
			if json.Unmarshal(raw, &v) != nil || climbing.MatchString(v) {
				return "", "", false
			}
			dir = commandDir(dir, v)
		}
	}
	command, ok = shellcmd.FromToolInput(in.Input)
	return command, dir, ok && command != ""
}

// shellArguments neither replace the command nor change what it does.
var shellArguments = map[string]bool{
	"workdir": true, "cwd": true, "description": true, "timeout": true, "timeout_ms": true, "yield_time_ms": true, "max_output_tokens": true,
	"run_in_background": true, "sandbox_permissions": true, "justification": true,
}

// patchHeader is a patch line that the patch reader understands.
var patchHeader = regexp.MustCompile(`^\*\*\* (?:Begin Patch|End Patch|End of File|(?:Add File|Update File|Delete File|Move to): \S.*)$`)

// plainPatch reports a patch with no line that Codex may take for another
// file's header and the patch reader does not, nor a path with a ..
// component. Codex accepts some headers with leading spaces.
func plainPatch(input json.RawMessage) bool {
	var args map[string]string
	if json.Unmarshal(input, &args) != nil || len(args) != 1 {
		return false
	}
	for _, patch := range args {
		for line := range strings.Lines(patch) {
			line = strings.TrimRight(line, "\r\n")
			if strings.HasPrefix(strings.TrimSpace(line), "***") && (!patchHeader.MatchString(line) || climbing.MatchString(line)) {
				return false
			}
		}
	}
	return true
}

var plainPath = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)

// plainWriter reports a call whose every file change is one of its literal
// words: a program that only reads, or one of a few writers with options that
// do not change what they write, with plain output redirects. zsh and Bash
// read these words alike. Any other program may write files it does not name.
func plainWriter(c shellcmd.Call, root string) bool {
	// nohup may write nohup.out.
	if !shellcmd.RunsAsNamed(c) || len(c.Substitutions) > 0 || slices.Contains(c.Wrappers, "nohup") {
		return false
	}
	for _, r := range c.Redirects {
		switch {
		case strings.HasPrefix(r.Op, "<"):
			// zsh reads <1-3> as a pattern of numbers, not as input.
			return false
		case r.Op == ">&" && (r.Target == "1" || r.Target == "2"), r.Target == "/dev/null":
		case !r.Literal || r.Glob || !plainPath.MatchString(r.Target) || strings.HasPrefix(r.Target, "/dev/"):
			return false
		}
	}
	var options string
	switch c.Name {
	case "cd":
		return c.Literal && len(c.Argv) == 2 && plainPath.MatchString(c.Argv[1])
	case "touch":
	case "mkdir":
		options = "p"
	case "rm":
		options = "rRf"
	case "tee":
		options = "a"
	default:
		return knownReader(c, root)
	}
	if !c.Literal || lateOption(c.Argv[1:]) {
		return false
	}
	for _, a := range c.Argv[1:] {
		if flags, ok := strings.CutPrefix(a, "-"); ok {
			if flags == "" || strings.Trim(flags, options) != "" {
				return false
			}
		} else if !plainPath.MatchString(a) {
			return false
		}
	}
	return true
}

// readerOptions are the programs that write nothing and run nothing when
// every option matches. The read-only table in shellcmd admits options it
// does not know, which is too weak to prove that a rule does not apply.
var readerOptions = map[string]*regexp.Regexp{
	"sed":  regexp.MustCompile(`^-(?:[nErs]+|n?e)$`),
	"sort": regexp.MustCompile(`^-(?:[bdfghiMnRrsuVz]+|k[0-9.,bdfginr]*|t.?)$`),
	"uniq": regexp.MustCompile(`^-[cdiu]+$`),
	"grep": regexp.MustCompile(`^(?:-(?:[cEeFHhIiLlnoqRrsvwx]+|[ABCm][0-9]*)|--(?:include|exclude|exclude-dir|color)=.*)$`),
	"diff": regexp.MustCompile(`^-(?:[abBdiNqrstuwy]+|[UC]?[0-9]+)$`),
	"find": regexp.MustCompile(`^-(?:name|iname|path|ipath|type|maxdepth|mindepth|not|o|a|or|and|size|mtime|mmin|newer|empty|prune|print|print0)$`),
	"rg":   regexp.MustCompile(`^(?:-(?:[ceFgHiIlLnNoPsStTuUvwx]+|[ABCm]?[0-9]*)|--(?:files|hidden|no-ignore|line-number|ignore-case|count|files-with-matches|glob|type|fixed-strings|no-heading|color)(?:=.*)?)$`),
	"git": regexp.MustCompile(`^(?:-[0-9]+|-[abeEFilLMnpqsStUvwz]+[0-9]*|--(?:|all|abbrev-ref|author|branch|cached|color|decorate|format|graph|ignored|list|name-only|name-status|no-color|no-ext-diff|` +
		`no-merges|no-pager|no-patch|numstat|oneline|others|porcelain|pretty|short|show-current|show-toplevel|since|staged|stat|until|untracked-files)(?:=.*)?)$`),
	"test": testOption,
	"[":    testOption,
}

// zsh evaluates some words of printf and test as arithmetic, which can run a
// command: a number to print, or the operand of -t. Only text conversions
// and file or string tests are known.
var (
	testOption = regexp.MustCompile(`^-[defhLnrswxz]$`)
	textFormat = regexp.MustCompile(`^(?:[^%\\-]|%%|%-?[0-9]*s|\\[nrt\\])(?:[^%\\]|%%|%-?[0-9]*s|\\[nrt\\])*$`)
)

func init() {
	// These have no option that writes a file or runs a program.
	for _, name := range []string{"cat", "head", "tail", "wc", "cut", "tr", "ls", "stat", "du", "pwd", "echo", "printf", "basename", "dirname",
		"realpath", "readlink", "cmp", "true", "false", "jq"} {
		readerOptions[name] = nil
	}
}

// knownReader reports a call proven to change nothing and to run no other
// program: one of readerOptions that the read-only table accepts as well.
func knownReader(c shellcmd.Call, root string) bool {
	options, ok := readerOptions[c.Name]
	bare := c
	bare.Wrappers = nil // RunsAsNamed accepted them
	if !ok || !shellcmd.ReadsOnly(bare) {
		return false
	}
	if c.Name == "printf" {
		return len(c.Argv) > 1 && !slices.Contains(c.NonLiteral, 1) && textFormat.MatchString(c.Argv[1])
	}
	if options == nil {
		return true
	}
	args := c.Argv[1:]
	switch c.Name {
	case "find":
	case "sed":
		if !plainSed(c) || lateOption(args) {
			return false
		}
	default:
		if lateOption(args) {
			return false
		}
	case "test", "[":
		if slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, "[") }) {
			return false
		}
	case "git":
		// git status may refresh the index, git's own bookkeeping, which is
		// not counted as a change. git branch takes the word after --format
		// as its value and may then create a branch.
		// Another folder, or an option before the subcommand, may choose
		// another repository, whose configuration names programs to run.
		if !sameFolder(c.Cwd, root) || slices.ContainsFunc(args, func(a string) bool { return a == "--format" || !gitFormat.MatchString(a) }) {
			return false
		}
		if len(args) > 0 && args[0] == "--no-pager" {
			args = args[1:]
		}
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return false
		}
	}
	return c.Literal && !slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "-") && a != "-" && !options.MatchString(a) })
}

// gitFormat is an argument whose format letters only print the commit. The
// signature formats run gpg.
var gitFormat = regexp.MustCompile(`^(?:[^%]|%(?:[hHtTpPsbBnDd]|[ac][neEdrsIi]))*$`)

// sedScript prints, deletes or stops at numbered lines, or replaces simple
// text. Other scripts may write a file or run a command, and the versions of
// sed disagree on where a pattern or a label ends.
var sedScript = regexp.MustCompile(`^(?:[0-9$]+(?:,[0-9$]+)?)?(?:[pdq=]|s/[a-zA-Z0-9_ .,:=-]+/[a-zA-Z0-9_ .,:=-]*/[gp]*)$`)

func plainSed(c shellcmd.Call) bool {
	words, ok := shellcmd.SedScriptWords(c)
	return ok && len(words) > 0 && !slices.ContainsFunc(words, func(i int) bool { return !sedScript.MatchString(c.Argv[i]) })
}

// lateOption reports an option after an operand. macOS tools take it as a
// file name, and others as an option.
func lateOption(args []string) bool {
	option := func(a string) bool { return strings.HasPrefix(a, "-") && a != "-" }
	i := slices.IndexFunc(args, func(a string) bool { return !option(a) })
	return i >= 0 && slices.ContainsFunc(args[i:], option)
}

func sameFolder(a, b string) bool {
	x, err := os.Stat(a)
	y, err2 := os.Stat(b)
	return a != "" && err == nil && err2 == nil && os.SameFile(x, y)
}

// climbs reports a path or command with a .. component. The system resolves
// it after following links, so the cleaned path may name another file. So may
// a path with spaces around it that the client removes.
func climbs(in PerCallInput) bool {
	var args map[string]json.RawMessage
	if json.Unmarshal(in.Input, &args) != nil {
		return true
	}
	for _, key := range []string{"file_path", "notebook_path", "path", "command", "cmd"} {
		var v string
		// plainPatch reads the paths of a patch.
		if in.Tool != "apply_patch" && len(args[key]) > 0 && (json.Unmarshal(args[key], &v) != nil || climbing.MatchString(v)) {
			return true
		}
		if strings.HasSuffix(key, "path") && v != strings.TrimSpace(v) {
			return true
		}
	}
	return false
}

var climbing = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.])\.\.(?:[^A-Za-z0-9_.]|$)`)

var gitWriteOptions = regexp.MustCompile(`^-[AdfnqruvxX]+$`)

// gitWriter reports a git add, clean or rm in the repository at root, which
// change files but run no program the command names.
func gitWriter(c shellcmd.Call, root string) bool {
	return shellcmd.RunsOnlyItself(c) && c.Literal && len(c.Argv) > 1 && slices.Contains([]string{"add", "clean", "rm"}, c.Argv[1]) && sameFolder(c.Cwd, root) &&
		!slices.ContainsFunc(c.Argv[2:], func(a string) bool { return strings.HasPrefix(a, "-") && !gitWriteOptions.MatchString(a) })
}

// plainText is the text every shell reads alike: words of plain characters or
// quoted text, joined by pipes and separators, with plain output redirects.
// The parser and the shells disagree on some of what it leaves out, such as
// comments, escapes, globs, braces and variables.
var plainText = commandGrammar(`"[^"$\x60\\!\r]*"`)

func commandGrammar(quoted string) *regexp.Regexp {
	word := `(?:[a-zA-Z0-9_./,:@%+=-]|'[^'\r]*'|` + quoted + `)+`
	item := `(?:` + word + `|\[|\]|[12]?>>?[ \t]*[a-zA-Z0-9_./][a-zA-Z0-9_./-]*|[12]?>&[12])`
	return regexp.MustCompile(`^[ \t\n]*` + item + `(?:[ \t]+` + item + `|[ \t]*(?:&&|\|\||[;|\n])[ \t\n]*` + item + `)*[ \t]*;?[ \t\n]*$`)
}

// plainCommand reports a command of the one shape the filter reads: plain
// text and simple calls of literal words. Variables, wrappers, substitutions
// and compound commands leave too many ways to run something else. Only a
// first cd that all that follows depends on is read, since any other may fail
// or not last.
func plainCommand(command string, p shellcmd.Parsed) bool {
	return literalCommand(plainText, command, p)
}

func literalCommand(grammar *regexp.Regexp, command string, p shellcmd.Parsed) bool {
	return literalCalls(grammar, command, p, false)
}

// Only the caller checking every Proof folder can relax the leading cd restriction.
func literalCalls(grammar *regexp.Regexp, command string, p shellcmd.Parsed, placed bool) bool {
	if !grammar.MatchString(command) || p.Unavailable || !p.Flat || len(p.Vars) > 0 || len(p.Calls) == 0 {
		return false
	}
	for i, c := range p.Calls {
		// Another spelling of a known name, such as HEAD, may be another program.
		if len(c.Argv) == 0 || c.Argv[0] != c.Name || !c.Literal || len(c.Wrappers) > 0 || len(c.Substitutions) > 0 ||
			slices.ContainsFunc(c.Redirects, func(r shellcmd.Redirect) bool { return !r.Literal || strings.HasPrefix(r.Op, "<") }) {
			return false
		}
		if !placed && c.Name == "cd" {
			rest := firstCD.FindStringSubmatch(command)
			if i > 0 || rest == nil || strings.ContainsAny(strings.ReplaceAll(rest[1], "&&", ""), ";&\n") || strings.Contains(rest[1], "||") {
				return false
			}
		}
	}
	return true
}

var firstCD = regexp.MustCompile(`(?s)^\s*cd [a-zA-Z0-9_./-]+ && (.*)$`)

// writesConfigured reports a command that writes a file and also runs git or
// rg. Either may run a program its configuration names, and the command may
// have just written that program.
func writesConfigured(p shellcmd.Parsed) bool {
	configured, writes := false, false
	for _, c := range p.Calls {
		switch c.Name {
		case "git", "rg":
			configured = true
		case "tee", "touch", "mkdir", "rm":
			writes = true
		}
		writes = writes || slices.ContainsFunc(c.Redirects, func(r shellcmd.Redirect) bool {
			return r.Target != "/dev/null" && (r.Op != ">&" || r.Target != "1" && r.Target != "2")
		})
	}
	return configured && writes
}

// avoidsCommands reports a plain command proven to run none of the prefixes:
// every call is a known reader, cd or a git writer.
func avoidsCommands(p shellcmd.Parsed, root string, prefixes []string) bool {
	return !slices.ContainsFunc(p.Calls, func(c shellcmd.Call) bool {
		return slices.ContainsFunc(prefixes, func(p string) bool { return callRunsPrefix(c, strings.Fields(p)) }) ||
			c.Name != "cd" && !knownReader(c, root) && !(c.Name == "git" && gitWriter(c, root))
	})
}

// localPrograms neither open a connection nor run another program.
var localPrograms = map[string]bool{
	"cat": true, "head": true, "tail": true, "wc": true, "cut": true, "tr": true, "sort": true, "uniq": true, "grep": true, "rg": true,
	"sed": true, "find": true, "ls": true, "stat": true, "du": true, "pwd": true, "echo": true, "printf": true, "test": true, "[": true,
	"basename": true, "dirname": true, "realpath": true, "readlink": true, "diff": true, "cmp": true, "true": true, "false": true,
}

// localCall reports a call that reaches no other machine: a reader or a
// plain writer of local files. git is neither: even git status may fetch
// what a partial clone is missing.
func localCall(c shellcmd.Call, root string) bool {
	if !shellcmd.RunsAsNamed(c) || slices.ContainsFunc(c.Redirects, func(r shellcmd.Redirect) bool {
		return !r.Literal || strings.HasPrefix(r.Target, "/dev/") && r.Target != "/dev/null"
	}) {
		return false
	}
	if localPrograms[c.Name] {
		return knownReader(c, root)
	}
	return c.Name != "git" && plainWriter(c, root)
}

func changeTargets(root string, changes []constraints.FileChange) ([]scopeTarget, bool) {
	var out []scopeTarget
	for _, ch := range changes {
		if ch.Coverage == constraints.CoverageUnavailable || ch.Path == "" {
			return nil, false
		}
		t, ok := placeTarget(root, ch.Path, ch.Op == constraints.OpDelete)
		if !ok {
			return nil, false
		}
		out = append(out, t)
		if ch.OldPath != "" {
			// A move also takes the file from where it was.
			if t, ok = placeTarget(root, ch.OldPath, true); !ok {
				return nil, false
			}
			out = append(out, t)
		}
	}
	return out, true
}

func readTargets(root string, reads []string) ([]scopeTarget, bool) {
	var out []scopeTarget
	for _, rel := range reads {
		if rel == "" {
			return nil, false
		}
		t, ok := placeTarget(root, filepath.Join(root, filepath.FromSlash(rel)), false)
		if !ok || t.id == "" {
			return nil, false
		}
		out = append(out, t)
	}
	return out, true
}

// placeTarget names a file of the checkout. It refuses one outside it, one
// reached through a link, one with a second name, and a name that a file
// system may hold in more than one form.
func placeTarget(root, name string, remove bool) (scopeTarget, bool) {
	if strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r > '~' }) || slices.Contains(strings.Split(filepath.ToSlash(name), "/"), "..") {
		return scopeTarget{}, false
	}
	rel, err := filepath.Rel(root, name)
	if err != nil || !filepath.IsLocal(rel) {
		if rel, err = filepath.Rel(constraints.Canonical(root), name); err != nil || !filepath.IsLocal(rel) {
			return scopeTarget{}, false
		}
	}
	id, dir, ok := fileIdentity(root, rel)
	if !ok {
		return scopeTarget{}, false
	}
	return scopeTarget{rel: filepath.ToSlash(rel), delete: remove, dir: dir, id: id}, true
}

// fileIdentity follows rel from the checkout without following a link. ok is
// false for a link anywhere in it and for a file with another name. id is ""
// for a file that does not exist yet.
func fileIdentity(root, rel string) (id string, dir, ok bool) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return "", false, false
	}
	defer r.Close()
	at := "."
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		at = path.Join(at, part)
		info, err := r.Lstat(filepath.FromSlash(at))
		if os.IsNotExist(err) {
			return "", false, true
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return "", false, false
		}
		dir = info.IsDir()
		if !dir && (!info.Mode().IsRegular() || linkCount(info) != 1) {
			return "", false, false
		}
	}
	if dir {
		return "directory", true, true
	}
	return "file", false, true
}

// addsNothing reports a change that only takes text away.
func addsNothing(ch constraints.FileChange) bool {
	return strings.TrimSpace(strings.Join(ch.Added, "")) == ""
}

// mayEmpty reports a change that may destroy what the file holds, as deleting
// it does. A shell command can empty any file that it writes.
func (s scopeFacts) mayEmpty(t scopeTarget) bool {
	return t.id == "file" && !t.dir && (s.empties || s.shell != nil)
}

// relation compares the action with one part of a subject.
func (s scopeFacts) relation(a rulechoice.Alternative) scopeRelation {
	touches := func(targets []scopeTarget, known, deletes bool) scopeRelation {
		if !known {
			return scopeUnknown
		}
		for _, t := range targets {
			if deletes && !t.delete && !s.mayEmpty(t) {
				continue
			}
			if len(a.Paths) == 0 || slices.ContainsFunc(a.Paths, func(g string) bool { return globTouches(g, t) }) {
				return scopeApplies
			}
		}
		return scopeExcluded
	}
	switch a.Effect {
	case rulechoice.EffectChange:
		return touches(s.changes, s.changesKnown, false)
	case rulechoice.EffectDelete:
		return touches(s.changes, s.changesKnown, true)
	case rulechoice.EffectRead:
		return touches(s.reads, s.readsKnown, false)
	case rulechoice.EffectNetwork:
		if s.local {
			return scopeExcluded
		}
	case "":
		if s.inspector != "" && len(a.Commands) > 0 {
			for _, cmd := range a.Commands {
				if cmd == s.inspector || strings.HasPrefix(cmd, s.inspector+" ") {
					return scopeUnknown
				}
			}
			return scopeExcluded
		}
		if len(a.Commands) > 0 && s.commands && (s.shell == nil || avoidsCommands(*s.shell, s.root, a.Commands)) {
			return scopeExcluded
		}
	}
	return scopeUnknown
}

// excludes is whether every part of the subject, with its paths, is a proven
// mismatch.
func (s scopeFacts) excludes(subject rulechoice.Subject) bool {
	return len(subject.Any) > 0 && !slices.ContainsFunc(subject.Any, func(a rulechoice.Alternative) bool {
		return s.relation(a) != scopeExcluded
	})
}

// excludesEffects is whether the action has none of the subject's effects
// anywhere. A confirmed path may describe only one clause of a prose rule, so
// a different path alone does not leave the whole rule out.
func (s scopeFacts) excludesEffects(subject rulechoice.Subject) bool {
	anywhere := slices.Clone(subject.Any)
	for i := range anywhere {
		anywhere[i].Paths = nil
	}
	return s.excludes(rulechoice.Subject{Any: anywhere})
}

// globTouches reports whether a pattern may cover the target, a folder above
// it or, for a folder, anything below it. Case is ignored, since the file
// system may ignore it. A pattern that cannot be read covers everything.
func globTouches(glob string, t scopeTarget) bool {
	if strings.ContainsAny(glob, `{}[]\`) {
		return true
	}
	return globMeets(strings.Split(strings.ToLower(path.Clean(glob)), "/"), strings.Split(strings.ToLower(t.rel), "/"), t.dir)
}

func globMeets(glob, name []string, dir bool) bool {
	switch {
	case len(glob) == 0:
		return true // the pattern names this file or a folder above it
	case len(name) == 0 || name[0] == ".":
		// Something below a folder may match the rest, and a pattern for
		// everything in a folder covers making or removing the folder.
		return dir || len(glob) == 1 && glob[0] == "**"
	case glob[0] == "**":
		return len(glob) == 1 || dir || globMeets(glob[1:], name, dir) || globMeets(glob, name[1:], dir)
	}
	ok, err := path.Match(glob[0], name[0])
	return err != nil || ok && globMeets(glob[1:], name[1:], dir)
}

// skip is why this judged rule is not checked against the action, or "" when
// it is: its class (catalystClass.skip), then the scopes in use.
func (c *catalystClasses) skip(rule constraints.ActiveRule, class catalystClass, f perCallFrame, inspection string) string {
	key := rule.Source + "\x00" + rule.UID
	reason, ok := c.skipped[key]
	if !ok {
		reason = c.skipReason(rule, class, f, inspection)
		if c.skipped == nil {
			c.skipped = map[string]string{}
		}
		c.skipped[key] = reason
	}
	return reason
}

func (c *catalystClasses) skipReason(rule constraints.ActiveRule, class catalystClass, f perCallFrame, inspection string) string {
	if reason := class.skip(c.in, f, inspection, c.runStateWrite); reason != "" {
		return reason
	}
	// A warning never holds an action, so a rule that only warns needs a sign of
	// its commands before the judge is asked. Without one the judge can only
	// answer that it has too little evidence.
	if rule.Action == decide.ActionWarn && class.commandTriggered() && c.runStateWrite(f) == "" && !mentionsTrigger(c.in, class.triggers, rule.Text) {
		return untriggeredRuleNote
	}
	// Only a repository or personal rule has a scope the developer owns, and
	// a rule tied to an operation's identity has its own scope.
	if rule.Source != constraints.SourceRepo && rule.Source != constraints.SourcePersonal || rule.Selector != nil {
		return ""
	}
	if class.about != nil {
		if facts, ok := c.scopeFacts(f, inspection); ok && c.outsideOperation(f, rule.Text, *class.about, facts) {
			c.bindScope(f.call.Root, facts)
			return outsideSubjectNote
		}
	}
	if c.scopes.paths != "" && len(rule.Scope) > 0 && !slices.Contains(rule.Scope, "**") {
		facts, ok := c.scopeFacts(f, inspection)
		c.pathRules++
		if ok && facts.excludes(rulechoice.Subject{Any: []rulechoice.Alternative{
			{Effect: rulechoice.EffectChange, Paths: rule.Scope}, {Effect: rulechoice.EffectRead, Paths: rule.Scope}}}) {
			c.pathExcluded++
			if c.scopes.paths == devconfig.ScopePathsOn {
				c.bindScope(f.call.Root, facts)
				return outsidePathsNote
			}
		}
	}
	return ""
}

// bindScope ties the evaluation to the files as they were found, so a link
// placed since invalidates it.
func (c *catalystClasses) bindScope(root string, s scopeFacts) {
	if c.scopeBound {
		return
	}
	c.scopeBound = true
	for _, t := range slices.Concat(s.changes, s.reads) {
		c.facts = append(c.facts, scopeFileFact(root, t))
	}
}

func scopeFileFact(root string, t scopeTarget) catalystFact {
	return catalystFact{t.id + " " + t.rel, func(context.Context) string {
		id, _, ok := fileIdentity(root, filepath.FromSlash(t.rel))
		if !ok {
			return "linked " + t.rel
		}
		return id + " " + t.rel
	}}
}

// A literal file can narrow a single, complete instruction when the
// developer confirmed exactly that same file. Never infer a scope from
// a phrase embedded in a longer instruction or from a glob alone.
var namedChange = regexp.MustCompile("^(?:Do not change |Don't change |Never change |Ask before changing )([A-Za-z0-9_-][A-Za-z0-9_./-]*)(?: without asking)?[.]$")

func (c *catalystClasses) excludesNamedFile(root, text string, subject rulechoice.Subject, facts scopeFacts) bool {
	if len(subject.Any) != 1 || !facts.changesKnown || len(facts.changes) == 0 || facts.shell != nil {
		return false
	}
	a := subject.Any[0]
	if a.Effect != rulechoice.EffectChange || len(a.Paths) != 1 || len(a.Commands) != 0 || !facts.excludes(subject) {
		return false
	}
	name := a.Paths[0]
	match := namedChange.FindStringSubmatch(text)
	if match == nil || strings.HasPrefix(text, "Ask before") && strings.HasSuffix(text, " without asking.") || name != match[1] || path.Clean(name) != name || !filepath.IsLocal(name) || !strings.Contains(name, "/") || path.Ext(name) == "" {
		return false
	}
	id, dir, ok := fileIdentity(root, filepath.FromSlash(name))
	if !ok || dir || (id != "file" && id != "") {
		return false
	}
	// Absence also binds the decision. Recheck both sides before using
	// the verdict. A file created or a link added since
	// classification could make the two names refer to the same file.
	c.facts = append(c.facts, scopeFileFact(root, scopeTarget{rel: name, id: id}))
	return true
}
