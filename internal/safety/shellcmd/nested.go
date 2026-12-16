package shellcmd

import (
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Dialect is the language a nested command line is written in.
type Dialect string

const (
	// DialectSh is a command line in the shell's own syntax: the words of a
	// program that runs another (time, setsid, find -exec) or a string a
	// program hands to sh (watch, parallel).
	DialectSh Dialect = "sh"
	// DialectCmd is the Windows command interpreter's syntax (cmd /c).
	DialectCmd Dialect = "cmd"
	// DialectPowerShell is PowerShell's syntax (pwsh -Command).
	DialectPowerShell Dialect = "powershell"
)

// Nested is the command a call hands to a program that runs it, for the
// programs Parse does not open (Parse strips env, sudo, time, nohup and the
// like itself; cmd /c, PowerShell, watch, parallel, find -exec and the other
// launchers are read here). Parse is unchanged by this: a caller that wants to
// see through such a call asks NestedCommand for each call it reads.
type Nested struct {
	// Program is the name of the program that runs the command.
	Program string
	// Dialect is the syntax of Scripts.
	Dialect Dialect
	// Readable reports that Scripts are the whole of what runs. When false the
	// program runs a command that is not in the call's text (a non-literal
	// command, -EncodedCommand, a script file, an option this reader does not
	// know), and Reason says why.
	Readable bool
	Reason   string
	// Scripts are command lines to be read with Parse, one per command the
	// program runs.
	Scripts []string
}

// NestedCommand reads a call to a program that runs another command. ok is
// false when the call is not one, or when it runs no command (watch --help,
// ionice -p 12).
func NestedCommand(c Call) (n Nested, ok bool) {
	if !c.NameLiteral() || len(c.Argv) < 2 {
		return Nested{}, false
	}
	switch c.Name {
	case "cmd":
		return cmdCommand(c)
	case "pwsh", "powershell", "pwsh-preview":
		return powerShellCommand(c)
	case "watch":
		return watchCommand(c)
	case "parallel":
		return parallelCommand(c)
	case "find":
		return findCommand(c)
	case "flock":
		return flockCommand(c)
	case "arch":
		return archCommand(c)
	case "su", "fish":
		return commandOption(c)
	}
	if sp, found := launchers[c.Name]; found {
		return sp.run(c)
	}
	if opaqueLaunchers[c.Name] {
		return unreadable(c, c.Name+" runs a command this reader does not follow"), true
	}
	return Nested{}, false
}

// Reading is script, one of n's Scripts, as Parse should be given it to read
// the words the program sees. cmd and PowerShell never take a backslash as
// an escape, so for their dialects each backslash outside single quotes is
// doubled for the shell's reading to keep it: C:\Users stays a path, where
// the shell would read C:Users. A single-quoted one is literal already.
func (n Nested) Reading(script string) string {
	if n.Dialect == DialectSh {
		return script
	}
	return WindowsReading(script)
}

// WindowsReading is text with every backslash outside single quotes doubled,
// so that Parse keeps it as cmd and PowerShell do, which never take one as
// an escape.
func WindowsReading(text string) string {
	if !strings.Contains(text, `\`) {
		return text
	}
	var b strings.Builder
	quoted := false
	for i := 0; i < len(text); i++ {
		switch ch := text[i]; {
		case ch == '\'':
			quoted = !quoted
		case ch == '\\' && !quoted:
			b.WriteByte('\\')
		}
		b.WriteByte(text[i])
	}
	return b.String()
}

// Foreign reports whether call, read out of one of n's Scripts, is a construct
// of the dialect that Parse does not model: a PowerShell cmdlet that runs or
// fetches something, a cmd builtin that runs another command. Its text cannot
// be taken as a shell command's.
func (n Nested) Foreign(call Call) bool {
	if !call.NameLiteral() {
		return false
	}
	switch n.Dialect {
	case DialectCmd:
		switch call.Name {
		case "start", "call", "for", "if":
			return true
		}
	case DialectPowerShell:
		if powerShellAliases[call.Name] {
			return true
		}
		if verb, _, ok := strings.Cut(call.Name, "-"); ok {
			return !powerShellReadVerbs[verb]
		}
	}
	return false
}

// powerShellAliases are PowerShell's names for commands that run another
// command or fetch from the network, spelled without a verb.
var powerShellAliases = map[string]bool{
	"iex": true, "icm": true, "saps": true, "start": true, "curl": true, "wget": true, "iwr": true, "irm": true,
	"invoke": true, "call": true, "ii": true, "sajb": true, "start-job": true,
}

// powerShellReadVerbs are the verbs of the cmdlets that read or print and run
// nothing.
var powerShellReadVerbs = map[string]bool{
	"get": true, "test": true, "select": true, "measure": true, "format": true, "sort": true, "group": true,
	"compare": true, "out": true, "write": true, "convertto": true, "convertfrom": true, "resolve": true, "split": true, "join": true,
}

func unreadable(c Call, why string) Nested {
	return Nested{Program: c.Name, Dialect: DialectSh, Reason: why}
}

func readable(c Call, d Dialect, scripts ...string) Nested {
	return Nested{Program: c.Name, Dialect: d, Readable: true, Scripts: scripts}
}

// literalWords is Argv[from:to] when every word is literal.
func (c Call) literalWords(from, to int) ([]string, bool) {
	if from > to || to > len(c.Argv) {
		return nil, false
	}
	for k := from; k < to; k++ {
		if c.nonLit[k] {
			return nil, false
		}
	}
	return c.Argv[from:to], true
}

// joined is the words of Argv[from:to] separated by a blank: the string a
// program that hands its arguments to sh -c passes. ok is false when a word
// is not literal.
func (c Call) joined(from, to int) (string, bool) {
	ws, ok := c.literalWords(from, to)
	return strings.Join(ws, " "), ok
}

// argvScript is the command line that runs Argv[from:] as one command, each
// word quoted so that it stays one word. The command's name must be literal;
// another word that is not stands as a non-literal one.
func (c Call) argvScript(from, to int) (string, bool) {
	return c.script(from, to, func(k int) (string, bool, bool) { return c.Argv[k], !c.nonLit[k], c.isGlob(k) })
}

// script is the command line of the words word gives for Argv[from:to]: each
// quoted so that it stays one word (a glob stays a glob), and one that is
// not literal standing as a non-literal word. The first must be literal.
func (c Call) script(from, to int, word func(k int) (w string, lit, glob bool)) (string, bool) {
	if from >= to || to > len(c.Argv) {
		return "", false
	}
	parts := make([]string, 0, to-from)
	for k := from; k < to; k++ {
		w, lit, glob := word(k)
		if !lit {
			if k == from {
				return "", false
			}
			parts = append(parts, `"$x"`)
			continue
		}
		q, ok := quoteWord(w, glob)
		if !ok {
			return "", false
		}
		parts = append(parts, q)
	}
	return strings.Join(parts, " "), true
}

// launcher is a program that runs the command which follows its options.
type launcher struct {
	// short and val are the option letters that take no value and that take
	// one; long and longVal are the same for long names. noCommand are the
	// letters and long names that make the program act on a process that
	// already runs instead.
	short, val, noCommand string
	long, longVal, longNo []string
	// positional is the count of words between the options and the command.
	positional int
}

type skipResult int

const (
	skipFound skipResult = iota
	skipNoCommand
	skipUnknown
)

// skip steps over the program's options and positional words and returns
// the index of the command's first word.
func (l launcher) skip(c Call, from int) (int, skipResult) {
	j := from
loop:
	for j < len(c.Argv) {
		if c.nonLit[j] {
			break
		}
		w := c.Argv[j]
		switch {
		case w == "--":
			j++
			break loop
		case w == "-" || !strings.HasPrefix(w, "-"):
			break loop
		case strings.HasPrefix(w, "--"):
			name, _, hasVal := strings.Cut(w[2:], "=")
			switch {
			case slices.Contains(l.longNo, name):
				return 0, skipNoCommand
			case slices.Contains(l.longVal, name):
				j++
				if !hasVal {
					j++
				}
			case slices.Contains(l.long, name):
				j++
			default:
				return 0, skipUnknown
			}
		default:
			letters := w[1:]
			next := j + 1
			for k := 0; k < len(letters); k++ {
				switch ch := letters[k]; {
				case strings.IndexByte(l.noCommand, ch) >= 0:
					return 0, skipNoCommand
				case strings.IndexByte(l.val, ch) >= 0:
					if k+1 == len(letters) {
						next++
					}
					k = len(letters)
				case strings.IndexByte(l.short, ch) >= 0:
				default:
					return 0, skipUnknown
				}
			}
			j = next
		}
	}
	j += l.positional
	if j >= len(c.Argv) {
		return 0, skipNoCommand
	}
	return j, skipFound
}

func (l launcher) run(c Call) (Nested, bool) {
	j, res := l.skip(c, 1)
	switch res {
	case skipNoCommand:
		return Nested{}, false
	case skipUnknown:
		return unreadable(c, c.Name+" takes an option this reader does not know"), true
	}
	script, ok := c.argvScript(j, len(c.Argv))
	if !ok {
		return unreadable(c, c.Name+" runs a command whose name cannot be read"), true
	}
	return readable(c, DialectSh, script), true
}

// launchers are the programs whose arguments, after options, are the command
// they run directly (no shell between them).
var launchers = map[string]launcher{
	"setsid":     {short: "cfwVh", long: []string{"ctty", "fork", "wait", "version", "help"}},
	"ionice":     {short: "thV", val: "cnpPu", noCommand: "pPu", long: []string{"ignore", "help", "version"}, longVal: []string{"class", "classdata"}, longNo: []string{"pid", "pgid", "uid"}},
	"chronic":    {short: "ev"},
	"taskset":    {short: "achV", noCommand: "p", long: []string{"all-tasks", "cpu-list", "help", "version"}, longNo: []string{"pid"}, positional: 1},
	"chrt":       {short: "bfiordRavhV", val: "TPD", noCommand: "mp", long: []string{"batch", "fifo", "idle", "other", "rr", "deadline", "reset-on-fork", "all-tasks", "verbose", "help", "version"}, longVal: []string{"sched-runtime", "sched-period", "sched-deadline"}, longNo: []string{"max", "pid"}, positional: 1},
	"caffeinate": {short: "dimsu", val: "tw"},
	"unbuffer":   {short: "p"},
}

// opaqueLaunchers are programs that run a command given on their command line
// and that this reader does not follow.
var opaqueLaunchers = map[string]bool{
	"unshare": true, "nsenter": true, "chroot": true, "runuser": true, "pkexec": true, "runas": true,
	"systemd-run": true, "proxychains": true, "proxychains4": true, "torify": true, "tsocks": true, "firejail": true,
	"bwrap": true, "sandbox-exec": true, "strace": true, "ltrace": true, "valgrind": true, "rlwrap": true, "entr": true,
	"xvfb-run": true, "dbus-run-session": true, "dbus-launch": true, "fakeroot": true, "eatmydata": true,
}

// flockCommand is flock: `flock file command...`, or `flock file -c string`.
func flockCommand(c Call) (Nested, bool) {
	for k := 1; k < len(c.Argv); k++ {
		if c.nonLit[k] {
			continue
		}
		w := c.Argv[k]
		if w != "-c" && w != "--command" && !strings.HasPrefix(w, "--command=") {
			continue
		}
		val := ""
		switch {
		case strings.HasPrefix(w, "--command="):
			val = strings.TrimPrefix(w, "--command=")
		case k+1 < len(c.Argv) && !c.nonLit[k+1]:
			val = c.Argv[k+1]
		default:
			return unreadable(c, "flock runs a command that cannot be read"), true
		}
		return readable(c, DialectSh, val), true
	}
	return launcher{short: "sexunoFhV", val: "wE", long: []string{"shared", "exclusive", "unlock", "nonblock", "nb", "no-fork", "close", "conflict-exit-code", "help", "version"}, longVal: []string{"timeout", "wait"}, positional: 1}.run(c)
}

// commandOption is a program that runs the command line given to its -c
// (--command): su, which hands it to the user's shell, and fish. Its
// syntax is read as the shell's. su with no -c starts a shell this reader
// does not follow; fish with none runs a script file, as sh does.
func commandOption(c Call) (Nested, bool) {
	for k := 1; k < len(c.Argv); k++ {
		w := c.Argv[k]
		if c.nonLit[k] || !strings.HasPrefix(w, "-") {
			continue
		}
		if w == "--" {
			break
		}
		val, attached := strings.CutPrefix(w, "--command=")
		// -c, or a cluster of letters that ends in it (-lc).
		short := len(w) > 1 && w[1] != '-' && strings.HasSuffix(w, "c") && onlyLetters(w[1:])
		if !attached && !short && w != "--command" && !(c.Name == "su" && w == "--session-command") {
			continue
		}
		if !attached {
			if k+1 >= len(c.Argv) || c.nonLit[k+1] {
				return unreadable(c, c.Name+" runs a command line that cannot be read"), true
			}
			val = c.Argv[k+1]
		}
		return readable(c, DialectSh, val), true
	}
	if c.Name == "su" {
		return unreadable(c, "su runs a command this reader does not follow"), true
	}
	return Nested{}, false
}

// archCommand is macOS arch: `arch -arm64 command...`.
func archCommand(c Call) (Nested, bool) {
	j := 1
	for j < len(c.Argv) && !c.nonLit[j] && strings.HasPrefix(c.Argv[j], "-") && c.Argv[j] != "--" {
		if c.Argv[j] == "-e" || c.Argv[j] == "-d" {
			j++
		}
		j++
	}
	if j < len(c.Argv) && !c.nonLit[j] && c.Argv[j] == "--" {
		j++
	}
	if j >= len(c.Argv) {
		return Nested{}, false
	}
	script, ok := c.argvScript(j, len(c.Argv))
	if !ok {
		return unreadable(c, "arch runs a command whose name cannot be read"), true
	}
	return readable(c, DialectSh, script), true
}

// watchCommand is watch: the words after the options are one command line
// that sh runs, or with -x a command run directly.
func watchCommand(c Call) (Nested, bool) {
	l := launcher{short: "bcCdegphrtvwxzV", val: "nq",
		long:    []string{"beep", "color", "no-color", "differences", "errexit", "chgexit", "help", "precise", "no-rerun", "no-title", "version", "no-wrap", "exec"},
		longVal: []string{"interval", "equexit"}}
	j, res := l.skip(c, 1)
	switch res {
	case skipNoCommand:
		return Nested{}, false
	case skipUnknown:
		return unreadable(c, "watch takes an option this reader does not know"), true
	}
	direct := false
	for _, w := range c.Argv[1:j] {
		if w == "--exec" || (strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && strings.ContainsRune(w[1:], 'x')) {
			direct = true
		}
	}
	if direct {
		script, ok := c.argvScript(j, len(c.Argv))
		if !ok {
			return unreadable(c, "watch runs a command whose name cannot be read"), true
		}
		return readable(c, DialectSh, script), true
	}
	script, ok := c.joined(j, len(c.Argv))
	if !ok {
		return unreadable(c, "watch runs a command line that cannot be read"), true
	}
	return readable(c, DialectSh, script), true
}

var parallelDelims = []string{":::", "::::", ":::+", "::::+", "--"}

// parallelCommand is GNU parallel and moreutils parallel: the command (or,
// with none, each argument after :::) is a command line sh runs.
func parallelCommand(c Call) (Nested, bool) {
	const val = "jnNaSdEIlLPsT"
	long := []string{"keep-order", "verbose", "bar", "eta", "progress", "will-cite", "halt", "null", "dry-run", "quote", "xargs", "max-args", "tag", "line-buffer", "group", "ungroup", "shell-quoting"}
	longVal := []string{"jobs", "max-args", "max-replace-args", "arg-file", "delimiter", "eof", "replace", "max-lines", "colsep", "results", "joblog", "timeout", "retries", "halt", "link"}
	j := 1
	argFile := false // -a / --arg-file: the arguments are read from a file
	for j < len(c.Argv) && !c.nonLit[j] && strings.HasPrefix(c.Argv[j], "-") && !slices.Contains(parallelDelims, c.Argv[j]) {
		w := c.Argv[j]
		if strings.HasPrefix(w, "--") {
			name, _, hasVal := strings.Cut(w[2:], "=")
			switch {
			case slices.Contains(longVal, name):
				argFile = argFile || name == "arg-file"
				j++
				if !hasVal {
					j++
				}
			case slices.Contains(long, name):
				j++
			default:
				return unreadable(c, "parallel takes an option this reader does not know"), true
			}
			continue
		}
		next := j + 1
		for k := 1; k < len(w); k++ {
			ch := w[k]
			switch {
			case ch == 'S':
				return unreadable(c, "parallel runs the command on a remote host"), true
			case strings.IndexByte(val, ch) >= 0:
				argFile = argFile || ch == 'a'
				if k+1 == len(w) {
					next++
				}
				k = len(w)
			case strings.IndexByte("kvXmqtr0", ch) >= 0:
			default:
				return unreadable(c, "parallel takes an option this reader does not know"), true
			}
		}
		j = next
	}
	end := len(c.Argv)
	delim := -1
	for k := j; k < len(c.Argv); k++ {
		if !c.nonLit[k] && slices.Contains(parallelDelims, c.Argv[k]) {
			end, delim = k, k
			break
		}
	}
	if j >= end {
		// No command: each argument after the delimiter is one.
		if delim < 0 || c.Argv[delim] == "::::" || c.Argv[delim] == "::::+" {
			return unreadable(c, "parallel runs commands it reads from elsewhere"), true
		}
		var scripts []string
		for k := delim + 1; k < len(c.Argv); k++ {
			if c.nonLit[k] {
				return unreadable(c, "parallel runs a command that cannot be read"), true
			}
			if !slices.Contains(parallelDelims, c.Argv[k]) {
				scripts = append(scripts, c.Argv[k])
			}
		}
		if len(scripts) == 0 {
			return Nested{}, false
		}
		return readable(c, DialectSh, scripts...), true
	}
	base, ok := c.joined(j, end)
	if !ok {
		return unreadable(c, "parallel runs a command line that cannot be read"), true
	}
	return parallelWithArguments(c, base, j, delim, argFile)
}

// parallelWithArguments is the command line parallel runs once for each
// argument it is given: with no {} in the command the argument is appended to
// it, quoted; with {} it takes the place of each {}. delim is the index of the
// first ::: (or --), or -1 when the arguments come from standard input.
func parallelWithArguments(c Call, base string, cmdStart, delim int, argFile bool) (Nested, bool) {
	notRead := func(why string) (Nested, bool) {
		return unreadable(c, "parallel runs "+why+" that this reader does not follow"), true
	}
	hasPlaceholder := strings.Contains(base, "{")
	if hasPlaceholder {
		// The command's own name may come from the argument.
		if strings.Contains(c.Argv[cmdStart], "{") {
			return unreadable(c, "parallel runs a command line that cannot be read"), true
		}
		// Only {} is substituted: {.}, {/}, {1}, {= perl =} and any other
		// brace construct change the argument or the command.
		if strings.Contains(strings.ReplaceAll(base, "{}", ""), "{") {
			return unreadable(c, "parallel runs a command line that cannot be read"), true
		}
	}
	if argFile {
		return notRead("arguments it reads from a file")
	}
	var items []string
	if delim >= 0 {
		groups := 0
		for k := delim; k < len(c.Argv); k++ {
			if !c.nonLit[k] && slices.Contains(parallelDelims, c.Argv[k]) {
				if w := c.Argv[k]; w == "::::" || w == "::::+" {
					return notRead("arguments it reads from a file")
				}
				groups++
				continue
			}
			if c.nonLit[k] {
				return notRead("arguments that cannot be read")
			}
			items = append(items, c.Argv[k])
		}
		if groups > 1 {
			return notRead("arguments from several sources")
		}
	} else {
		// Standard input: each line is appended, and stands as a word the
		// call does not show, as xargs's input does.
		items = []string{""}
	}
	if len(items) == 0 {
		return readable(c, DialectSh, base), true
	}
	scripts := make([]string, 0, len(items))
	for _, item := range items {
		arg := `"$x"`
		if delim >= 0 {
			q, err := syntax.Quote(item, syntax.LangBash)
			if err != nil {
				return notRead("arguments that cannot be read")
			}
			arg = q
		}
		if hasPlaceholder {
			scripts = append(scripts, strings.ReplaceAll(base, "{}", arg))
		} else {
			scripts = append(scripts, base+" "+arg)
		}
	}
	return readable(c, DialectSh, scripts...), true
}

// findCommand is find's -exec, -execdir, -ok and -okdir: each is a command run
// directly, whose words end at a ; or +. A {} in its words stands for the
// files find reaches, which lie in its starting directories: the command is
// read once per starting directory with {} standing for it, the most it can
// reach.
func findCommand(c Call) (Nested, bool) {
	idx := c.FlagArgIndexes("exec")
	if len(idx) == 0 {
		return Nested{}, false
	}
	roots := []int{-1} // -1 is the working directory, find's root when it names none
	if len(c.Operands) > 0 && c.opIdx[0] < idx[0] {
		roots = roots[:0]
		for i := range c.Operands {
			if c.opIdx[i] < idx[0] {
				roots = append(roots, c.opIdx[i])
			}
		}
	}
	var scripts []string
	for _, from := range idx {
		to := from
		for to < len(c.Argv) && !(c.Argv[to] == ";" || c.Argv[to] == "+") {
			to++
		}
		placeholder := slices.ContainsFunc(c.Argv[from:to], func(w string) bool { return strings.Contains(w, "{}") })
		for _, root := range roots {
			script, ok := c.findScript(from, to, root)
			if !ok {
				return unreadable(c, "find -exec runs a command whose name cannot be read"), true
			}
			scripts = append(scripts, script)
			if !placeholder {
				break // the same command for every root
			}
		}
	}
	return readable(c, DialectSh, scripts...), true
}

// findScript is argvScript for find's command Argv[from:to] with each {}
// standing for the starting directory Argv[root] (the working directory when
// root is -1). A command named by {} is the name of a file find reaches.
func (c Call) findScript(from, to, root int) (string, bool) {
	rootWord, rootLit, rootGlob := ".", true, false
	if root >= 0 {
		rootWord, rootLit, rootGlob = c.Argv[root], !c.nonLit[root], c.isGlob(root)
	}
	return c.script(from, to, func(k int) (string, bool, bool) {
		w := c.Argv[k]
		switch {
		case c.nonLit[k] || !strings.Contains(w, "{}"):
			return w, !c.nonLit[k], c.isGlob(k)
		case k == from:
			return w, false, false
		}
		return strings.ReplaceAll(w, "{}", rootWord), rootLit, rootGlob
	})
}

func (c Call) isGlob(k int) bool {
	_, ok := c.globs[k]
	return ok
}

// quoteWord quotes w so the shell reads it as one word: all of it, or, for a
// glob, all but its metacharacters, so it stays a glob.
func quoteWord(w string, glob bool) (string, bool) {
	if !glob {
		q, err := syntax.Quote(w, syntax.LangBash)
		return q, err == nil
	}
	var b strings.Builder
	for len(w) > 0 {
		at := strings.IndexAny(w, "*?[]")
		if at < 0 {
			at = len(w)
		}
		if at > 0 {
			q, err := syntax.Quote(w[:at], syntax.LangBash)
			if err != nil {
				return "", false
			}
			b.WriteString(q)
		}
		if at < len(w) {
			b.WriteByte(w[at])
			at++
		}
		w = w[at:]
	}
	return b.String(), true
}

// cmdCommand is cmd /c (and /k, /r): the rest of the line is the command.
func cmdCommand(c Call) (Nested, bool) {
	for j := 1; j < len(c.Argv); j++ {
		if c.nonLit[j] {
			return unreadable(c, "cmd runs a command line that cannot be read"), true
		}
		w := c.Argv[j]
		if len(w) < 2 || w[0] != '/' {
			return unreadable(c, "cmd runs something other than a /c command line"), true
		}
		switch strings.ToLower(w)[1] {
		case 'c', 'k', 'r':
			words, ok := c.literalWords(j+1, len(c.Argv))
			if !ok {
				return unreadable(c, "cmd runs a command line that cannot be read"), true
			}
			script := strings.Join(append([]string{w[2:]}, words...), " ")
			script = strings.TrimSpace(script)
			if script == "" {
				return Nested{}, false
			}
			// cmd expands %VAR% and !VAR!, escapes with ^ and does not
			// quote with ' or ` as the shell does: such a line is not read
			// the way Parse would read it.
			if strings.ContainsAny(script, "%!^'`$") {
				return unreadable(c, "cmd runs a command line with syntax this reader does not follow"), true
			}
			return readable(c, DialectCmd, script), true
		case 'd', 'q', 'a', 'u', 's', 'x', 'y':
			if len(w) != 2 {
				return unreadable(c, "cmd takes an option this reader does not know"), true
			}
		case 'e', 'f', 'v', 't':
			if len(w) < 3 || w[2] != ':' {
				return unreadable(c, "cmd takes an option this reader does not know"), true
			}
		default:
			return Nested{}, false // /? and the like run nothing
		}
	}
	return Nested{}, false
}

// powerShellOptions are the PowerShell command-line parameters this reader
// tells apart. Each is spelled by any prefix of its name at least min long, or
// by one of its aliases.
var powerShellOptions = []struct {
	full    string
	min     int
	aliases []string
	kind    byte // 'c' command, 'e' encoded command, 'f' script file, 'v' takes a value
}{
	{"command", 1, nil, 'c'},
	{"encodedcommand", 1, []string{"ec"}, 'e'},
	{"encodedarguments", 2, []string{"ea"}, 'e'},
	{"file", 1, nil, 'f'},
	{"executionpolicy", 2, []string{"ep"}, 'v'},
	{"workingdirectory", 2, []string{"wd"}, 'v'},
	{"windowstyle", 1, nil, 'v'},
	{"inputformat", 2, []string{"if"}, 'v'},
	{"outputformat", 1, []string{"of"}, 'v'},
	{"configurationname", 2, nil, 'v'},
	{"settingsfile", 2, nil, 'v'},
	{"custompipename", 2, nil, 'v'},
	{"version", 1, nil, 'v'},
}

func powerShellOption(name string) byte {
	for _, o := range powerShellOptions {
		if slices.Contains(o.aliases, name) || (len(name) >= o.min && strings.HasPrefix(o.full, name)) {
			return o.kind
		}
	}
	return 0
}

// powerShellCommand is pwsh/powershell -Command: the rest of the line is the
// command. A script file, an encoded command and a command read from standard
// input are not in the call's text.
func powerShellCommand(c Call) (Nested, bool) {
	for j := 1; j < len(c.Argv); j++ {
		if c.nonLit[j] {
			return unreadable(c, c.Name+" runs a command line that cannot be read"), true
		}
		w := c.Argv[j]
		name := strings.ToLower(strings.TrimLeft(w, "-/"))
		if name == "" || (w[0] != '-' && w[0] != '/') {
			return unreadable(c, c.Name+" runs a script or command line this reader does not follow"), true
		}
		switch powerShellOption(strings.SplitN(name, ":", 2)[0]) {
		case 'c':
			words, ok := c.literalWords(j+1, len(c.Argv))
			if !ok || len(words) == 0 || words[0] == "-" {
				return unreadable(c, c.Name+" runs a command line that cannot be read"), true
			}
			script := strings.Join(words, " ")
			// {…} is a script block, and ` is PowerShell's escape: neither is
			// the shell's.
			if strings.ContainsAny(script, "{`") {
				return unreadable(c, c.Name+" runs a command line with syntax this reader does not follow"), true
			}
			return readable(c, DialectPowerShell, script), true
		case 'e':
			return unreadable(c, c.Name+" runs an encoded command"), true
		case 'f':
			return unreadable(c, c.Name+" runs a script file"), true
		case 'v':
			if !strings.Contains(name, ":") {
				j++
			}
		}
	}
	return Nested{}, false
}
