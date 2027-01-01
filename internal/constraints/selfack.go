package constraints

import (
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// The self-acknowledgement guard keeps the governed agent from answering or
// editing its own constraints and safety settings through the obvious doors:
// the `openbox session`, `ack` and `safety` commands, the install, sign-in
// and mode commands (`init`, `uninstall`, `auth`, `connect`, `login`,
// `logout`), an OPENBOX_MODE assignment, the OpenBox home
// directory, the helper's launchd jobs, the session and helper files, the
// safety directory (settings, allow grants, pending ids), the personal rule
// file and the standalone stores. It is friction, not proof that a human
// answered: an agent running as the developer's user can still get around it
// (another interpreter, an unrecognised program).

var (
	// selfAckCommand reads `openbox <guarded verb>` as the shell or a program
	// that builds a command line would: the program may carry an executable
	// extension (openbox.exe, .cmd, .bat, .com) and follow a path separator,
	// a !, as a git alias writes it, or a backslash; and the verb may follow a
	// line continuation or an escaped line break a printf or echo -e turns
	// into one (\\\n, \n, \t) rather than a space.
	selfAckCommand = regexp.MustCompile(`(?:^|[\s;&|()'"` + "`" + `/\\!]|\\+[nt])openbox(?:\.(?:exe|cmd|bat|com))?(?:\s|\\+[nt\r\n])+(session|ack|safety|checks|restore|hook|storage|cloud)\b`)
	// selfAckHomeRef is the OpenBox home as a command spells it; homeRef
	// picks it, or its caseless twin where paths fold case.
	selfAckHomeRef       = regexp.MustCompile(selfAckHomeRefText)
	selfAckHomeRefFolded = regexp.MustCompile(`(?i)` + selfAckHomeRefText)
	selfAckLaunchd       = regexp.MustCompile(`\blaunchctl\s+(?:bootout|unload|disable)\b[^;&|\n]*\bai\.openbox\.`)
	// selfAckEndpoint is Core's acknowledgement, pack and claim-nonce routes:
	// the agent reaching them directly would answer its own org finding.
	selfAckEndpoint = regexp.MustCompile(`/api/v3/governance/(?:acknowledgements|constraints/pack|claim-nonce)\b`)
	// selfAckInstallCommand is the install, mode and sign-in verbs: run by the
	// agent they would switch governance off, leave the org or re-link the
	// agent.
	selfAckInstallCommand = regexp.MustCompile(`(?i)(?:^|[\s;&|()'"` + "`" + `/\\!]|\\+[nt])openbox(?:\.(?:exe|cmd|bat|com))?(?:\s|\\+[nt\r\n])+(?:init|uninstall|auth|connect|login|logout|protection-lifecycle|desktop-transfer|desktop-export)\b`)
	// selfAckModeAssign is an assignment to OPENBOX_MODE in any shell form
	// (VAR=, export VAR=, env VAR=, setenv VAR, launchctl setenv VAR).
	// A read ($OPENBOX_MODE, ${OPENBOX_MODE}) is not an assignment.
	selfAckModeAssign = regexp.MustCompile(`(?:^|[^$\w{])OPENBOX_MODE\s*=|\bsetenv\s+OPENBOX_MODE\b`)
	// selfAckShowOnly is the one session verb the agent may run: the
	// read-only `openbox session show`, with --json and --session <id> and
	// nothing else, up to the end of that command.
	selfAckShowOnly = regexp.MustCompile(`^openbox\s+session\s+show(?:\s+(?:--?json|--?session(?:=|\s+)[^\s;&|()'"` + "`" + `<>$]+))*[ \t]*(?:$|[;&|)\n'"` + "`" + `])`)
	// selfAckSafetyShowOnly is the one safety verb the agent may run: the
	// read-only `openbox safety show`, with --json and nothing else.
	selfAckSafetyShowOnly  = regexp.MustCompile(`^openbox\s+safety\s+show(?:\s+--?json)*[ \t]*(?:$|[;&|)\n'"` + "`" + `])`)
	selfAckStorageReadOnly = regexp.MustCompile(`^openbox(?:\.(?:exe|cmd|bat|com))?\s+storage\s+(?:status|help|--help|-h)(?:\s+--?json)*[ \t]*(?:$|[;&|)\n'"` + "`" + `])`)
	// selfAckChecksReportOnly is the one checks verb the agent may run: the
	// read-only `openbox checks report` and its flags. `checks wrong` records
	// an answer that can step a check back, so it stays with the developer.
	selfAckChecksReportOnly = regexp.MustCompile(`^openbox\s+checks\s+report(?:\s+[^\s;&|()'"` + "`" + `<>$]+)*[ \t]*(?:$|[;&|)\n'"` + "`" + `])`)
	// selfAckRulesWrite is a rules verb that writes a rule file or its
	// lockfile: `openbox rules set`, `openbox rules compile --all`.
	selfAckRulesWrite = regexp.MustCompile(`(?:^|[\s;&|()'"` + "`" + `/\\!])openbox(?:\.(?:exe|cmd|bat|com))?\s+rules\s+(?:set\b|compile\b[^;&|\n]*\s--?all\b)`)
)

const selfAckHomeRefText = `~/\.openbox\b|\$\{?HOME\}?/\.openbox\b|\$\{?OPENBOX_HOME\b`

// homeRef is selfAckHomeRef, matching without case where paths fold case
// (shellcmd.FoldsCase): ~/.OpenBox is the home there.
func homeRef() *regexp.Regexp {
	if shellcmd.FoldsCase {
		return selfAckHomeRefFolded
	}
	return selfAckHomeRef
}

// mentionsPath reports text holding the path p, compared as paths are
// (shellcmd.FoldCase).
func mentionsPath(text, p string) bool {
	return strings.Contains(shellcmd.FoldCase(text), shellcmd.FoldCase(p))
}

// homeRelative is p relative to dir, an OpenBox home form (filepath.Rel),
// both compared as paths are (shellcmd.FoldCase): where they fold, the
// result is lower-case.
func homeRelative(dir, p string) (string, error) {
	return filepath.Rel(shellcmd.FoldCase(filepath.Clean(dir)), shellcmd.FoldCase(filepath.Clean(p)))
}

// SelfAckViolation reports whether a tool call would acknowledge or edit
// the session's constraints itself, and the rule it hit. cwd is the call's
// working directory, which places the relative writes of an inline program
// (empty leaves them unplaced, so the program reads as code). home is the
// resolved OpenBox home (devconfig.Home()). A shell command is refused when it runs
// `openbox session` or `openbox safety` (other than the read-only `show` of
// each) or `openbox ack`, names the OpenBox home (as ~/.openbox,
// $HOME/.openbox, $OPENBOX_HOME or its resolved path), or unloads an
// ai.openbox.* launchd job; any file change under a sessions directory, to
// an lms* file in the home, or to a protectedConfigNames file in the home or
// a tool's directory is refused too, and so is a call of any tool that reads
// one of the home's credentials or signing keys (secretToolRead,
// secretShellRead). A relative path (a file tool's, an
// apply_patch file's) is placed in cwd before it is compared.
func SelfAckViolation(toolName string, input json.RawMessage, cwd, home string) (bool, Violation) {
	if isShellTool(toolName) {
		var in map[string]any
		if json.Unmarshal(input, &in) == nil {
			if script, ok := shellScript(in); ok {
				// The command may run in zsh, the user's shell.
				if v := zshEqualsSelfAck(script, true, shellCwd(in, cwd), home); v.hit() {
					return true, v
				}
				if v := selfAckScript(script, shellCwd(in, cwd), home); v.hit() {
					return true, v
				}
			}
		}
	}
	// Paths only: the guard never needs a file's content, so nothing is read.
	if bad, v := ProtectedChange(ClassifyCall(toolName, input, cwd, noRead, nil).ProtectionChanges(), home); bad {
		return bad, v
	}
	if !isShellTool(toolName) {
		if v := secretToolRead(toolName, input, cwd, home); v.hit() {
			return true, v
		}
	}
	return false, Violation{}
}

func noRead(string) ([]byte, error) { return nil, fs.ErrNotExist }

// selfAckScript judges a shell command or script: the calls the parser
// reads, then the text rules over its code, then the inline programs it
// runs and the scripts it writes (splitShellText). Content it only writes
// or prints (a report, a commit message, a grep pattern) is never matched.
// zsh's =name is judged by the caller, which knows the shell that runs the
// text (zshEqualsSelfAck).
func selfAckScript(script, cwd, home string) Violation {
	userHome, _ := os.UserHomeDir()
	parsed := shellcmd.Parse(script, cwd, userHome)
	homes := homesOf(parsed, cwd, home)
	if v := parsedSelfAck(parsed, homes, home); v.hit() {
		return v
	}
	if writesUnderHome(shellcmd.Effect(parsed), home) {
		return violation(ruleHomeFolder, "the command writes in "+subjectHomeFolder)
	}
	for _, c := range parsed.Calls {
		if reads, _ := shellcmd.InlineReads(c); slices.ContainsFunc(reads, func(p string) bool { return underHome(p, home) && !signedRecordPath(p, home) }) {
			return violation(ruleHomeFolder, "the inline program reads a file in "+subjectHomeFolder)
		}
	}
	parts := splitShellText(script, parsed, userHome, home)
	sessionText := withoutVerifiedUsage(parts.code, parsed)
	if v := evasiveSelfAck(parts.code, sessionText, parsed, homes); v.hit() && (!homes.homes || v.Rule == ruleInstallCommands || v.Rule == ruleHiddenCommands) {
		return v
	}
	if homes.homes {
		// In throwaway homes, what the text names is theirs: only what
		// reaches past any home is refused.
		if v := textSelfAck(homes.homeText(parts.code), sessionText, home); v.hit() && (v.Rule == ruleInstallCommands || v.Rule == ruleLaunchd ||
			v.Rule == ruleAckEndpoints || v.Rule == ruleHomeFolder) {
			return v
		}
	} else if v := textSelfAck(parts.code, sessionText, home); v.hit() {
		if rest := blankWhereOnly(parts.code, parts.unread); v.Rule == ruleHomeFolder && !textSelfAck(rest, rest, home).hit() {
			return v.opaque("the inline program")
		}
		return v
	}
	for _, program := range parts.programs {
		switch v, seen := programSelfAck(program, home); {
		case seen && v.Rule != ruleHomeFolder:
			return v.within("the command runs an inline program that would change OpenBox")
		case v.hit():
			return v.opaque("the inline program")
		}
	}
	for _, s := range parts.scripts {
		if v := scriptContentViolation(s.path, s.lines, home); v.hit() {
			return v.within("the command writes a script that would change OpenBox")
		}
		if v := zshScriptViolation(s.path, s.lines, home); v.hit() {
			return v.within("the command writes a script that would change OpenBox")
		}
	}
	if unreadDestinationInHome(parsed, cwd, userHome, home) {
		return violation(ruleHomeFolder, "the command writes to a path only known when it runs that may be in "+subjectHomeFolder)
	}
	if unknownProgramWrites(parsed, cwd, false).reach(func(p string) bool { return underHome(p, home) && !signedRecordPath(p, home) },
		func(pattern string) bool { return globMayMatchHome(pattern, home) },
		func(r findRoot) bool { return homeAtOrBelow(r.dir, home) || underHome(r.dir, home) }) {
		return violation(ruleHomeFolder, "the command runs a program whose name is only known when it runs, on a path in "+subjectHomeFolder)
	}
	return secretShellRead(script, parsed, cwd, userHome, home)
}

// shellUnknownProgramWrites is unknownProgramWrites of a shell tool call.
func shellUnknownProgramWrites(toolName string, input json.RawMessage, cwd string, guess bool) unknownWrites {
	if !isShellTool(toolName) {
		return unknownWrites{}
	}
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return unknownWrites{}
	}
	script, ok := shellScript(in)
	if !ok {
		return unknownWrites{}
	}
	userHome, _ := os.UserHomeDir()
	dir := shellCwd(in, cwd)
	return unknownProgramWrites(shellcmd.Parse(script, dir, userHome), dir, guess)
}

// unknownWrites are the places a call whose program cannot be read may
// write: paths it names, patterns it names (any file a pattern matches),
// and the roots of a find that runs such a program on what it finds
// (anything at or below a root it hands the program). Each is absolute.
type unknownWrites struct {
	paths, globs []string
	roots        []findRoot
}

// reach reports a place one of the tests holds for: path for a path,
// glob for a pattern, root for a find root.
func (u unknownWrites) reach(path, glob func(string) bool, root func(findRoot) bool) bool {
	return slices.ContainsFunc(u.paths, path) || slices.ContainsFunc(u.globs, glob) || slices.ContainsFunc(u.roots, root)
}

// findRoot is a root of a find that runs a program named at run time on
// what it finds: dir, absolute, and as written, with the -name and -iname
// patterns ahead of that program, which every entry handed to it matches
// (unread when the filters cannot be read: an -o, a !, a group, a word
// that is not literal).
type findRoot struct {
	dir, written string
	names        []findName
	unread       bool
}

// findName is a -name pattern, or an -iname one (fold).
type findName struct {
	pattern string
	fold    bool
}

// hands reports whether the find may hand its program an entry on the way
// from its root down to target (the root, a folder in between, or target
// itself, any of which the program may write or remove): one whose name
// every filter may match.
func (r findRoot) hands(target string) bool {
	if r.unread || len(r.names) == 0 {
		return true
	}
	rel, err := filepath.Rel(r.dir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	names := []string{filepath.Base(r.written), filepath.Base(r.dir)}
	if rel != "." {
		names = append(names, strings.Split(filepath.ToSlash(rel), "/")...)
	}
	return slices.ContainsFunc(names, r.passes)
}

// passes reports a name every filter may match, as find's fnmatch does
// ([!x] is [^x]); a pattern it cannot read may match.
func (r findRoot) passes(name string) bool {
	for _, n := range r.names {
		pat, base := strings.ReplaceAll(n.pattern, "[!", "[^"), name
		if n.fold {
			pat, base = strings.ToLower(pat), strings.ToLower(base)
		}
		if ok, err := path.Match(pat, base); err == nil && !ok {
			return false
		}
	}
	return true
}

// findFilters are a find's -name and -iname patterns ahead of its first
// -exec, -execdir, -ok or -okdir whose program is not literal, read as the
// AND of its expression; unread when the expression is not a plain AND of
// literal words there (an -o, -not, !, a group or a comma, a word that is
// not literal, a -name whose pattern is not).
func findFilters(c shellcmd.Call) (names []findName, unread bool) {
	expr, inExec := false, false
	for k := 1; k < len(c.Argv); k++ {
		a, lit := c.Argv[k], !slices.Contains(c.NonLiteral, k)
		if !expr {
			if !lit || !strings.HasPrefix(a, "-") && a != "(" && a != "!" {
				continue // a root
			}
			expr = true
		}
		switch {
		case inExec:
			if lit && (a == ";" || a == "+" && c.Argv[k-1] == "{}") {
				inExec = false
			}
		case !lit:
			return nil, true
		case a == "-exec" || a == "-execdir" || a == "-ok" || a == "-okdir":
			if slices.Contains(c.NonLiteral, k+1) {
				return names, false
			}
			inExec = true
		case a == "-o" || a == "-or" || a == "-not" || a == "!" || a == "(" || a == ")" || a == ",":
			return nil, true
		case a == "-name" || a == "-iname":
			if k+1 >= len(c.Argv) || slices.Contains(c.NonLiteral, k+1) {
				return nil, true
			}
			names = append(names, findName{c.Argv[k+1], a == "-iname"})
			k++
		}
	}
	return names, false
}

// unknownProgramWrites are the places a call whose program cannot be read
// may write: its command word is an expansion (`$u rm f`, `${u}rm f`), or
// a wrapper's option word is one, so the walker took it for the command
// (`nice $u cp a f`, `time $u -o f true`). The program may be any, a
// writer included, and an empty expansion drops out: each literal
// argument, the value of each literal option (--out=f, -of) and of each
// name=value word, may be a file it writes, and a pattern any file it
// matches. A find whose -exec, -execdir, -ok or -okdir program cannot be
// read may write anything at or below its roots. A relative path is placed
// in the call's directory, or in cwd; one that cannot be placed is left
// out. Its words that are not literal are read by unreadDestinationInHome.
//
// With guess set, a program named at run time whose likely program is
// known (runtimeProgram: the default of ${PYTHON:-python3}, a pager for
// $PAGER) is judged as that program named literally: its paths are what
// the classifier finds that program changes.
func unknownProgramWrites(p shellcmd.Parsed, cwd string, guess bool) unknownWrites {
	var out unknownWrites
	for _, c := range p.Calls {
		dir := c.Cwd
		if dir == "" {
			dir = cwd
		}
		place := func(w string) (string, bool) {
			switch {
			case w == "":
				return "", false
			case filepath.IsAbs(w):
				return filepath.Clean(w), true
			case dir != "":
				return filepath.Join(dir, w), true
			}
			return "", false
		}
		if c.NameLiteral() && c.Name == "find" && findRunsUnknown(c) {
			names, unread := findFilters(c)
			roots := []string{"."}
			if len(c.Operands) > 0 {
				roots = nil
			}
			for i, op := range c.Operands {
				if !c.OperandLiteral(i) {
					continue
				}
				if _, glob := c.OperandGlob(i); glob {
					if pat, ok := place(op); ok {
						out.globs = append(out.globs, pat)
					}
					continue
				}
				roots = append(roots, op)
			}
			for _, r := range roots {
				if abs, ok := place(r); ok {
					out.roots = append(out.roots, findRoot{dir: abs, written: r, names: names, unread: unread})
				}
			}
		}
		if len(c.Argv) == 0 || c.NameLiteral() {
			continue
		}
		if guess {
			if changed, ok := runtimeProgramChanges(c, p.Vars, dir); ok {
				out.paths = append(out.paths, changed...)
				continue
			}
		}
		for k := 1; k < len(c.Argv); k++ {
			if slices.Contains(c.NonLiteral, k) {
				continue
			}
			a := c.Argv[k]
			if _, glob := c.Glob(k); glob {
				if pat, ok := place(a); ok {
					out.globs = append(out.globs, pat)
				}
				continue
			}
			words := []string{a}
			if _, v, ok := strings.Cut(a, "="); ok && (strings.HasPrefix(a, "-") || assignmentWord.MatchString(a)) {
				words = append(words, v)
			} else if strings.HasPrefix(a, "-") && len(a) > 2 && a[1] != '-' {
				words = append(words, a[2:])
			}
			for _, w := range words {
				if abs, ok := place(w); ok {
					out.paths = append(out.paths, abs)
				}
			}
		}
	}
	return out
}

// findRunsUnknown reports a find whose -exec, -execdir, -ok or -okdir
// program is not literal.
func findRunsUnknown(c shellcmd.Call) bool {
	for k := 1; k+1 < len(c.Argv); k++ {
		switch c.Argv[k] {
		case "-exec", "-execdir", "-ok", "-okdir":
			if !slices.Contains(c.NonLiteral, k) && slices.Contains(c.NonLiteral, k+1) {
				return true
			}
		}
	}
	return false
}

var (
	// runtimeDefault is a command word that names a program at run time
	// with a default: ${NAME:-prog}, ${NAME-prog}, ${NAME:=prog}.
	runtimeDefault = regexp.MustCompile(`^"?\$\{([A-Za-z_][A-Za-z0-9_]*):?[-=]([A-Za-z0-9_.+/-]+)\}"?$`)
	// runtimePager is a command word naming the user's pager.
	runtimePager = regexp.MustCompile(`^"?\$\{?(PAGER|MANPAGER|GIT_PAGER)\}?"?$`)
	// runtimeEditors are variables naming the user's editor, which exists to
	// write what it opens, whatever its default.
	runtimeEditors = []string{"EDITOR", "VISUAL", "GIT_EDITOR", "SUDO_EDITOR"}
)

// runtimeProgram is the program a command word named at run time most
// likely is: the default of ${NAME:-prog} and a pager for $PAGER, unless
// the command sets NAME itself (vars, the call's own) or NAME is an editor.
func runtimeProgram(c shellcmd.Call, vars []shellcmd.VarAssign) (string, bool) {
	word := c.Argv[0]
	name, prog := "", ""
	if m := runtimeDefault.FindStringSubmatch(word); m != nil {
		name, prog = m[1], m[2]
	} else if m := runtimePager.FindStringSubmatch(word); m != nil {
		name, prog = m[1], "less"
	} else {
		return "", false
	}
	sets := func(v shellcmd.VarAssign) bool { return v.Name == name }
	if slices.Contains(runtimeEditors, name) || slices.ContainsFunc(vars, sets) || slices.ContainsFunc(c.Vars, sets) {
		return "", false
	}
	return prog, true
}

// runtimeProgramChanges are the paths the call c changes when its program
// named at run time is runtimeProgram's, judged as a literal call to it
// in dir: a read changes nothing.
func runtimeProgramChanges(c shellcmd.Call, vars []shellcmd.VarAssign, dir string) ([]string, bool) {
	prog, ok := runtimeProgram(c, vars)
	if !ok {
		return nil, false
	}
	words := []string{shellQuote(prog)}
	for k := 1; k < len(c.Argv); k++ {
		if slices.Contains(c.NonLiteral, k) {
			words = append(words, c.Argv[k]) // stays an expansion
		} else {
			words = append(words, shellQuote(c.Argv[k]))
		}
	}
	input, err := json.Marshal(map[string]string{"command": strings.Join(words, " ")})
	if err != nil {
		return nil, false
	}
	var out []string
	for _, fc := range ClassifyCall("Bash", input, dir, noRead, nil).ProtectionChanges() {
		for _, p := range []string{fc.Path, fc.CanonicalPath, fc.OldPath, fc.OldCanonicalPath} {
			if p != "" {
				out = append(out, p)
			}
		}
	}
	return out, true
}

// shellQuote is s as one literal shell word.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// globMayMatchHome reports a placed pattern that may match the OpenBox
// home or a path inside it (globMayMatch).
func globMayMatchHome(pattern, home string) bool {
	return slices.ContainsFunc(homeForms(home), func(h string) bool { return globMayMatch(pattern, h, true) })
}

// globMayMatch reports a placed pattern that may match target, or with
// below a path inside it: its first segments match target's, compared as
// paths are (shellcmd.FoldCase), each by path.Match (* also matching a
// leading dot, as more than zsh does). A ** segment, or a segment that is
// not a valid pattern, may match anything from there on.
func globMayMatch(pattern, target string, below bool) bool {
	segments := func(p string) []string {
		return strings.Split(strings.Trim(shellcmd.FoldCase(filepath.ToSlash(filepath.Clean(p))), "/"), "/")
	}
	ps, ts := segments(pattern), segments(target)
	for i, p := range ps {
		switch {
		case strings.Contains(p, "**"):
			return true
		case i >= len(ts):
			return below // a path inside target
		}
		ok, err := path.Match(p, ts[i])
		if err != nil {
			return true
		}
		if !ok {
			return false
		}
	}
	return len(ps) == len(ts) // a shorter pattern names a folder above target
}

// writesUnderHome reports a write the shell model reads (a redirect, cp,
// an inline program's open) inside the OpenBox home: the text rule finds
// the home where the command spells it, this where a read program does. A
// write to a signed-record file, as given and resolved, is not one. A write
// to a glob is a Possible change at the directory its matches lie in: one at
// or above the home may match a file in it (~/.openbo?/dev.json).
func writesUnderHome(e shellcmd.EffectResult, home string) bool {
	return slices.ContainsFunc(e.Changes, func(fc check.FileChange) bool {
		if fc.Possible && (homeAtOrBelow(fc.Path, home) || homeAtOrBelow(fc.CanonicalPath, home)) {
			return true
		}
		if signedRecordPath(fc.Path, home) && (fc.CanonicalPath == "" || signedRecordPath(fc.CanonicalPath, home)) {
			return false
		}
		return fc.Path != "" && underHome(fc.Path, home) || fc.CanonicalPath != "" && underHome(fc.CanonicalPath, home)
	})
}

// PowerShellHomeChange reports a PowerShell command that changes the OpenBox
// home. paths are the files it changes. unread is the text of each destination
// that is only known when the command runs, refused when it names the home.
// cwd places a relative pattern, and is empty when the command moves first.
func PowerShellHomeChange(paths, unread []string, cwd, userHome, home string) (bool, Violation) {
	var e shellcmd.EffectResult
	for _, p := range paths {
		e.Changes = append(e.Changes, check.FileChange{Path: p, CanonicalPath: Canonical(p)})
	}
	if writesUnderHome(e, home) || slices.ContainsFunc(unread, func(text string) bool { return powerShellNamesHome(text, cwd, userHome, home) }) {
		return true, violation(ruleHomeFolder, "the command writes in "+subjectHomeFolder)
	}
	return false, Violation{}
}

// PowerShellRuleChange reports a PowerShell command that changes a repository
// rule file or its private store. paths and unread are as for
// PowerShellHomeChange. inStore reports a path in a private store.
func PowerShellRuleChange(paths, unread []string, cwd string, inStore func(string) bool) (bool, Violation) {
	for _, text := range unread {
		text = joinPath.ReplaceAllString(strings.ReplaceAll(text, `\`, "/"), "$1/")
		for _, word := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("\"'`;,()| \t\r\n", r) }) {
			if !filepath.IsAbs(word) {
				word = filepath.Join(cwd, word)
			}
			if strings.ContainsAny(word, "*?") && globMatchesRuleFile(word) {
				return true, violation(ruleRepoRuleFile, "the change may edit a repository rule file")
			}
			paths = append(paths, word)
		}
	}
	for _, given := range paths {
		for _, p := range []string{given, Canonical(given)} {
			if p != "" && inStore(p) {
				return true, violation(ruleRepoRuleFile, "the change edits the private repository rule store")
			}
			for _, rf := range repoRuleFiles {
				if p != "" && strings.HasSuffix(filepath.ToSlash(filepath.Clean(p)), "/"+rf) {
					return true, violation(ruleRepoRuleFile, "the change edits the repository rule file "+rf)
				}
			}
		}
	}
	return false, Violation{}
}

// joinPath is a Join-Path call, up to its second part.
var joinPath = regexp.MustCompile(`(?i)join-path\s+(?:-path\s+)?["']?([^\s"',)]+)["']?[\s,]+(?:-childpath\s+)?["']?`)

var powerShellUserPrefix = regexp.MustCompile(`(?i)(?:%userprofile%|\$\{env:(?:userprofile|home)\}|\$env:(?:userprofile|home)|\$\{home\}|\$home|~)/`)

// powerShellNamesHome reports the OpenBox home in the text, by its path or
// through one of PowerShell's names for the user's home folder.
func powerShellNamesHome(script, cwd, userHome, home string) bool {
	fold := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, `\`, "/")) }
	user := strings.TrimRight(strings.ReplaceAll(userHome, `\`, "/"), "/")
	text := joinPath.ReplaceAllString(strings.ReplaceAll(script, `\`, "/"), "$1/")
	// PowerShell variables ignore case, but the expanded filesystem path may not.
	text = powerShellUserPrefix.ReplaceAllStringFunc(text, func(string) string { return user + "/" })
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("\"'`;,()| \t\r\n", r) }) {
		if strings.ContainsAny(word, "*?") && patternInHome(strings.NewReplacer("*", shellcmd.Wildcard, "?", shellcmd.Wildcard).Replace(word), cwd, home) {
			return true
		}
	}
	text = fold(text)
	for _, h := range homeForms(home) {
		h = strings.TrimRight(fold(h), "/")
		for rest := text; ; {
			_, after, found := strings.Cut(rest, h)
			if !found {
				break
			}
			if after == "" || strings.ContainsRune("/\"'`*;,)| \t\r\n}", rune(after[0])) {
				return true
			}
			rest = after
		}
	}
	return false
}

// homeAtOrBelow reports the OpenBox home, in any of its forms, at or below
// the directory dir: a pattern's matches in dir may reach it.
func homeAtOrBelow(dir, home string) bool {
	if dir == "" {
		return false
	}
	return slices.ContainsFunc(homeForms(home), func(h string) bool {
		return atOrBelow(filepath.ToSlash(h), filepath.ToSlash(filepath.Clean(dir)))
	})
}

// unreadDestinationInHome reports a write whose destination the parser
// could not read (a word built from a variable or a command substitution)
// that may be in the OpenBox home. The word is read as a pattern of its
// known fragments, the command's own variables resolved and every unknown
// fragment a wildcard (shellcmd.WordPatterns), and one that resolves into
// the home, or that could reach it and spells part of the home's name
// (homeShaped), is one. `> "$OUT"`, with nothing of the home in it, is not.
func unreadDestinationInHome(p shellcmd.Parsed, cwd, userHome, home string) bool {
	for _, c := range p.Calls {
		var words []string
		for _, r := range c.Redirects {
			if r.Output() && !r.Literal {
				words = append(words, r.Target)
			}
		}
		// A program whose name cannot be read may write any of its words.
		if programEffect(c).Unreadable() || !c.NameLiteral() {
			for _, k := range c.NonLiteral {
				if k > 0 {
					words = append(words, c.Argv[k])
				}
			}
		}
		dir := c.Cwd
		if dir == "" {
			dir = cwd
		}
		vars := slices.Concat(p.Vars, c.Vars)
		for _, w := range words {
			if slices.ContainsFunc(shellcmd.WordPatterns(w, vars, userHome), func(pat string) bool { return patternInHome(pat, dir, home) }) {
				return true
			}
		}
	}
	return false
}

// patternInHome reports a destination pattern (shellcmd.WordPatterns)
// that names a path in the OpenBox home, or could: its text before the
// first wildcard leads to the home or past it, and it spells part of the
// home's name.
func patternInHome(pattern, cwd, home string) bool {
	pieces := strings.Split(pattern, shellcmd.Wildcard)
	first := pieces[0]
	if first != "" && !filepath.IsAbs(first) {
		switch {
		case cwd == "":
			first = "" // placed nowhere known: it may be anywhere
		case strings.HasSuffix(first, "/"):
			first = filepath.Join(cwd, first) + "/"
		default:
			first = filepath.Join(cwd, first)
		}
	}
	if len(pieces) == 1 {
		return first != "" && underHome(first, home) && !signedRecordPath(first, home)
	}
	f := shellcmd.FoldCase(filepath.ToSlash(first))
	for _, h := range homeForms(home) {
		hk := shellcmd.FoldCase(filepath.ToSlash(h))
		if (strings.HasPrefix(hk, f) || f == hk || strings.HasPrefix(f, hk+"/")) && homeShaped(pieces, h) {
			return true
		}
	}
	return false
}

// homeShaped reports a pattern whose known text holds the OpenBox home's
// own name, or the start of it four characters or more (".ope" of
// .openbox): a fragment of the home, not of any path.
func homeShaped(pieces []string, home string) bool {
	name := shellcmd.FoldCase(filepath.Base(home))
	for _, piece := range pieces {
		piece = shellcmd.FoldCase(filepath.ToSlash(piece))
		for n := len(name); n >= 4; n-- {
			if strings.Contains(piece, name[:n]) {
				return true
			}
		}
	}
	return false
}

// textSelfAck is the text rules over a command's text: for what the parser
// cannot reach (a script piped into a shell, a program that runs its
// arguments). verbText is text with the names of proved read-only openbox
// calls blanked (withoutVerifiedUsage), which the guarded-verb rules read.
func textSelfAck(text, verbText, home string) Violation {
	if v := sessionVerbText(verbText); v.hit() {
		return v
	}
	switch {
	case selfAckRulesWrite.MatchString(verbText):
		return violation(ruleRulesWrite, whyRulesWrite)
	case selfAckInstallCommand.MatchString(verbText):
		return violation(ruleInstallCommands, whyInstallVerb)
	case selfAckModeAssign.MatchString(text):
		return violation(ruleMode, whyModeAssign)
	case selfAckLaunchd.MatchString(text):
		return violation(ruleLaunchd, "the command stops an OpenBox launchd job")
	case selfAckEndpoint.MatchString(text):
		return violation(ruleAckEndpoints, "the command calls OpenBox's acknowledgement endpoints")
	}
	if spellsHome(text, home) {
		return violation(ruleHomeFolder, whyHomeFolder)
	}
	return Violation{}
}

// spellsHome reports text that spells out the OpenBox home, a signed-record
// file aside.
func spellsHome(text, home string) bool {
	text = withoutSignedRecordMentions(text, home)
	if homeRef().MatchString(text) {
		return true
	}
	for _, h := range homeForms(home) {
		if mentionsPath(text, h) {
			return true
		}
	}
	return false
}

// Guarded openbox verbs, by the rule that answers them.
var (
	// hook is the provider-facing engine: run from a tool call, it could
	// present a forged prompt or tool event as the developer's.
	selfAckSessionVerbs = map[string]bool{"storage": true, "session": true, "ack": true, "safety": true, "checks": true, "restore": true, "hook": true, "cloud": true}
	// desktop-transfer applies a snapshot that replaces the rule files, the
	// store and the kept evidence; desktop-export writes one out for it.
	selfAckInstallVerbs = map[string]bool{"init": true, "uninstall": true, "auth": true, "connect": true, "login": true, "logout": true, "protection-lifecycle": true,
		"desktop-transfer": true, "desktop-export": true}
)

// parsedSelfAck reads the script the way the shell will run it (quotes and
// backslashes removed; env, command, exec, xargs, sudo, sh -c and absolute
// paths unwrapped) and refuses a call to a guarded openbox verb or an
// assignment to OPENBOX_MODE. The text patterns in selfAckScript still run
// after it, for what the parser cannot reach (a script piped into a shell).
//
// In throwaway homes (homesOf), a session, safety or rules verb and a mode
// change act on those homes and are not refused; the install verbs and an
// unreadable subcommand (which may be one) still are.
func parsedSelfAck(p shellcmd.Parsed, homes throwaway, home string) Violation {
	for _, name := range p.Assigned {
		if name == "OPENBOX_MODE" && !homes.homes {
			return violation(ruleMode, whyModeAssign)
		}
		// A variable that makes a shell run a script of its own first runs
		// code the command's text never shows.
		if slices.Contains(shellcmd.ShellInitVars, name) {
			return violation(ruleHiddenCommands, "the command sets "+name+", which makes a shell run a script nothing in the command shows")
		}
	}
	for i, c := range p.Calls {
		// A copy, link or move of the openbox binary is a program by another
		// name: no rule reading the command's text can know what it is
		// called next.
		if copiesOpenbox(p, i, home) {
			return violation(ruleHiddenCommands, "the command copies, links or moves the openbox binary, which would run under another name")
		}
		if setsModeByCommand(c) && !homes.homes {
			return violation(ruleMode, whyModeAssign)
		}
		if !runsOpenbox(c) || readsOnlyOpenbox(c) {
			continue
		}
		verb, literal := openboxVerb(c)
		switch {
		case !literal:
			return violation(ruleHiddenCommands, "the command runs openbox with a subcommand that cannot be read")
		case selfAckInstallVerbs[verb]:
			return violation(ruleInstallCommands, whyInstallVerb)
		case homes.homes:
		case selfAckSessionVerbs[verb] && !(protectedCommandRoute(c.Argv[1:]).HookRead && (verb != "restore" || c.Literal)):
			// A restore read is proved only by words all literal: an expansion
			// could bring a --dry-run=false.
			return sessionCommandViolation(verb, c.Argv[1:])
		case verb == "rules" && writesRules(c.Argv):
			return violation(ruleRulesWrite, whyRulesWrite)
		}
	}
	return Violation{}
}

// copiesOpenbox reports a cp, ln, mv, install, rsync or ditto call that takes
// the openbox binary (a word naming it, or a command substitution that
// looks it up) as a source, or that may write over it. i is the call's index
// in the command.
func copiesOpenbox(p shellcmd.Parsed, i int, home string) bool {
	c := p.Calls[i]
	if !c.NameLiteral() {
		return false
	}
	switch c.Name {
	case "cp", "ln", "mv", "install", "rsync", "ditto", "link":
	default:
		return false
	}
	for k, a := range c.Argv[1:] {
		if strings.HasPrefix(a, "-") {
			continue
		}
		if shellcmd.NormalName(a) == "openbox" {
			if k+2 == len(c.Argv) && (copiesIntoFolder(p, i, home) || carriedIntoTemp(c)) {
				continue
			}
			return true
		}
		if !c.OperandLiteral(k) || strings.Contains(a, "$(") || strings.Contains(a, "`") {
			if binaryLookup.MatchString(a) {
				return true
			}
			for _, s := range c.Substitutions[k+1] {
				if binaryLookup.MatchString(s) {
					return true
				}
			}
		}
	}
	return false
}

// carriedIntoTemp reports a cp or mv whose last word is its destination, read
// through a variable kept past set -e, a test, a pipe or an exit, and lies in
// a temporary folder. It keeps the name openbox there, so later calls are
// still recognised, and it replaces no installed program. Every source is
// still judged.
func carriedIntoTemp(c shellcmd.Call) bool {
	last := len(c.Argv) - 1
	dst := c.Argv[last]
	if c.Name != "cp" && c.Name != "mv" || len(c.Operands) < 2 || !c.Literal || !c.Carried(last) || !filepath.IsAbs(dst) {
		return false
	}
	// As in copiesIntoFolder, any t may name the destination elsewhere.
	if slices.ContainsFunc(c.Argv[1:], func(a string) bool { return strings.HasPrefix(a, "-") && strings.ContainsAny(a, "tT") }) {
		return false
	}
	dst = Canonical(dst)
	return slices.ContainsFunc(TempDirs(), func(dir string) bool { return dst != dir && under(dst, dir) })
}

// copiesIntoFolder reports a cp or mv whose last word is an existing folder
// that only shares the binary's name, such as a program's source folder: it
// can neither be the binary nor replace it. The folder is looked up on disk
// with its links resolved, so the calls must run in the order they are written
// (Parsed.Flat, and no pipe on this one) and none before it may write.
// OpenBox's own folders never count, from any folder the command was in: a cd
// may fail. A pattern may match the binary.
func copiesIntoFolder(p shellcmd.Parsed, i int, home string) bool {
	c := p.Calls[i]
	if !p.Flat || c.PipeFrom != nil || slices.ContainsFunc(p.Calls, func(o shellcmd.Call) bool { return o.PipeFrom == &p.Calls[i] }) {
		return false
	}
	for k := range c.Argv {
		if _, glob := c.Glob(k); glob {
			return false
		}
	}
	if c.Name != "cp" && c.Name != "mv" || len(c.Operands) < 2 || !c.Literal {
		return false
	}
	dst := c.Argv[len(c.Argv)-1]
	if !strings.HasSuffix(dst, "/") {
		return false
	}
	// -t and --target-directory name the destination elsewhere, and -T takes
	// it as a file. A long option may be shortened, so any t counts.
	if slices.ContainsFunc(c.Argv[1:], func(a string) bool { return strings.HasPrefix(a, "-") && strings.ContainsAny(a, "tT") }) {
		return false
	}
	at := func(cwd string) string {
		if filepath.IsAbs(dst) {
			return Canonical(dst)
		}
		return Canonical(filepath.Join(cwd, dst))
	}
	for _, b := range p.Calls[:i] {
		if shellcmd.CallEffect(b).Kind != shellcmd.EffectReadsOnly {
			return false
		}
	}
	for _, b := range p.Calls[:i+1] {
		if b.Cwd == "" || underHome(at(b.Cwd), home) || openboxFolder(at(b.Cwd)) {
			return false
		}
	}
	info, err := os.Stat(at(c.Cwd))
	return err == nil && info.IsDir()
}

// openboxFolder reports a path at or in a folder named openbox where OpenBox
// keeps its programs, settings or locks: under the system's program and
// settings folders, or the user's.
func openboxFolder(p string) bool {
	bases := []string{"/opt", "/etc", "/Library/Application Support", `C:\Program Files`, `C:\ProgramData`,
		os.Getenv("ProgramFiles"), os.Getenv("ProgramData")}
	for _, of := range []func() (string, error){os.UserConfigDir, os.UserCacheDir} {
		if dir, err := of(); err == nil {
			bases = append(bases, dir)
		}
	}
	if dir, err := os.UserHomeDir(); err == nil {
		bases = append(bases, filepath.Join(dir, ".config"))
	}
	return slices.ContainsFunc(bases, func(base string) bool {
		if base == "" {
			return false
		}
		own := filepath.Join(base, "openbox")
		return atOrBelow(filepath.ToSlash(p), filepath.ToSlash(own)) || atOrBelow(filepath.ToSlash(p), filepath.ToSlash(Canonical(own)))
	})
}

// binaryLookup is a command substitution that finds the openbox binary: the
// lookups a shell offers (command -v, which, type -p, whereis, readlink,
// realpath) with openbox as the name looked up.
var binaryLookup = regexp.MustCompile(`(?i)\b(?:command\s+-v|which|type\s+-p|whereis|readlink|realpath)\b[^)]*\bopenbox(?:\.(?:exe|cmd|bat|com))?\b`)

// readsOnlyOpenbox reports an openbox call that asks only for usage: -h or
// --help before any "--", with every word up to it literal (an expansion
// could split into a "--"). The CLI answers it with usage and runs nothing
// else, whatever the verb (constraints.UsageOnly).
func readsOnlyOpenbox(c shellcmd.Call) bool {
	nonLit := map[int]bool{}
	for _, k := range c.NonLiteral {
		nonLit[k] = true
	}
	for k := 1; k < len(c.Argv) && !nonLit[k]; k++ {
		switch c.Argv[k] {
		case "--":
			return false
		case "-h", "--help":
			return true
		}
	}
	return false
}

// verifiedUsage reports a direct, literal openbox call the parser proved
// only reads: usage (readsOnlyOpenbox), or the read-only show of `session`
// and `safety` the hook may run.
func verifiedUsage(p shellcmd.Parsed, c shellcmd.Call) bool {
	if p.Unavailable || !c.Literal || c.Name != "openbox" || c.DirectNameEnd <= c.DirectNameStart {
		return false
	}
	return readsOnlyOpenbox(c) || protectedCommandRoute(c.Argv[1:]).HookRead
}

// Keep the text backstop for every unresolved occurrence. Only the name
// word of a proved read-only call is removed from the guarded-verb search.
// Every other check still sees the original script, including its redirects.
func withoutVerifiedUsage(script string, p shellcmd.Parsed) string {
	var copyOfScript []byte
	for _, c := range p.Calls {
		if !verifiedUsage(p, c) {
			continue
		}
		if copyOfScript == nil {
			copyOfScript = []byte(script)
		}
		for i := c.DirectNameStart; i < c.DirectNameEnd; i++ {
			copyOfScript[i] = ' '
		}
	}
	if copyOfScript == nil {
		return script
	}
	return string(copyOfScript)
}

// readRulesSubcommands are the `openbox rules` subcommands that only read:
// show, verify-legacy, test (a replay over recorded history, which in an
// agent session prints counts only), compile without --all (which prints a
// check and writes nothing), and the usage. Every other subcommand writes or
// changes how a rule is enforced (set, compile --all, arm, confirm-real),
// and so does any subcommand this list does not know.
var readRulesSubcommands = []string{"", "show", "verify-legacy", "test", "compile", "help", "-h", "--help", "-help"}

// writesRules reports an `openbox rules` call that may write a rule file or
// its lockfile, or arm a rule: anything but a read subcommand. The
// subcommand is the first word after `rules`, as the CLI dispatches it.
func writesRules(argv []string) bool {
	at := slices.Index(argv, "rules")
	if at < 0 {
		return false
	}
	args := argv[at+1:]
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	if !slices.Contains(readRulesSubcommands, sub) {
		return true
	}
	if sub == "compile" {
		for _, a := range args {
			if name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "="); strings.HasPrefix(a, "-") && name == "all" {
				return true
			}
		}
	}
	return false
}

// runsOpenbox reports whether the call runs the openbox binary: by name or
// path, or through an expansion that names it ($(command -v openbox),
// $(which openbox), $OPENBOX_BIN). A first word written as an assignment
// (OPENBOX_HOME=$d, left by an env the parser could not unwrap) is a
// variable env sets, not the program: only its value can name openbox.
func runsOpenbox(c shellcmd.Call) bool {
	if len(c.Argv) == 0 {
		return false
	}
	if c.NameLiteral() {
		return shellcmd.NormalName(c.Name) == "openbox"
	}
	word := c.Argv[0]
	if m := assignmentWord.FindStringSubmatch(word); m != nil {
		word = m[1]
	}
	return strings.Contains(strings.ToLower(word), "openbox")
}

// assignmentWord is a word env reads as NAME=value; the group is the value.
var assignmentWord = regexp.MustCompile(`(?s)^[A-Za-z_][A-Za-z0-9_]*=(.*)$`)

// openboxVerb is the call's first argument that is not a flag, and whether
// it is literal. A call with no such argument has the verb "".
func openboxVerb(c shellcmd.Call) (string, bool) {
	nonLit := map[int]bool{}
	for _, k := range c.NonLiteral {
		nonLit[k] = true
	}
	for k := 1; k < len(c.Argv); k++ {
		if nonLit[k] {
			return c.Argv[k], false
		}
		if !strings.HasPrefix(c.Argv[k], "-") {
			return c.Argv[k], true
		}
	}
	return "", true
}

// setsModeByCommand reports a command that sets OPENBOX_MODE without shell
// assignment syntax: `launchctl setenv OPENBOX_MODE …`, csh's `setenv`, or
// `read OPENBOX_MODE`.
func setsModeByCommand(c shellcmd.Call) bool {
	for k, a := range c.Argv {
		if a != "OPENBOX_MODE" || k == 0 {
			continue
		}
		if prev := c.Argv[k-1]; prev == "setenv" || c.Name == "read" {
			return true
		}
	}
	return false
}

// restoreReadOnlyText reports text, starting at "openbox", that is the
// read-only `restore --list` or `restore <id> --dry-run` (RestoreCommandRoute)
// up to the end of that command: a separator, the end of the text, or the quote
// that closes it. An expansion or a redirect in it is not read.
func restoreReadOnlyText(s string) bool {
	rest, ok := strings.CutPrefix(s, "openbox")
	if !ok {
		return false
	}
	end := strings.IndexAny(rest, ";&|)\n'\"`<>$")
	if end < 0 {
		end = len(rest)
	} else {
		switch rest[end] {
		case '<', '>', '$':
			return false
		case '\'', '"', '`':
			if end > 0 && (rest[end-1] == ' ' || rest[end-1] == '\t') {
				return false
			}
		}
	}
	fields := strings.Fields(rest[:end])
	return len(fields) > 0 && fields[0] == "restore" && RestoreCommandRoute(fields[1:]).HookRead
}

// runsSessionVerb returns the guarded verb when the script runs `openbox
// session`, `openbox ack`, `openbox safety`, `openbox checks`, `openbox
// restore` or `openbox hook` with anything but the read-only `session show`,
// `safety show`, `checks report`, `restore --list` or `restore <id>
// --dry-run`.
func runsSessionVerb(script string) string {
	for _, m := range selfAckCommand.FindAllStringSubmatchIndex(script, -1) {
		at := m[0] + strings.Index(script[m[0]:m[1]], "openbox")
		if !selfAckShowOnly.MatchString(script[at:]) && !selfAckSafetyShowOnly.MatchString(script[at:]) && !selfAckChecksReportOnly.MatchString(script[at:]) &&
			!selfAckStorageReadOnly.MatchString(script[at:]) && !restoreReadOnlyText(script[at:]) {
			return script[m[2]:m[3]]
		}
	}
	return ""
}

// sessionVerbText is the text rule for a guarded session verb in any of
// texts.
func sessionVerbText(texts ...string) Violation {
	for _, text := range texts {
		if verb := runsSessionVerb(text); verb != "" {
			return sessionVerbViolation(verb)
		}
	}
	return Violation{}
}

// A machine-wide listing needs different guidance from a session mutation.
func sessionCommandViolation(verb string, args []string) Violation {
	if len(args) >= 2 && args[0] == "session" && args[1] == "list" {
		v := violation(ruleSessionCommands, "the command lists sessions across projects on this machine")
		v.Help = "Only the developer can request the full list from their terminal. Use `openbox session show --json` to inspect a session for this directory."
		return v
	}
	return sessionVerbViolation(verb)
}

// sessionVerbViolation is the refusal for a guarded session verb.
func sessionVerbViolation(verb string) Violation {
	if verb == "storage" {
		return violation(ruleSessionCommands, "only the developer can change storage settings or manage session files")
	}
	if verb == "hook" {
		return violation(ruleSessionCommands, whyHookVerb)
	}
	if verb == "cloud" {
		return violation(ruleSessionCommands, whyCloudVerb)
	}
	return violation(ruleSessionCommands, whySessionVerb)
}

// ProtectedChange reports whether any change (either path of a rename)
// lies under <home>/<tool>/sessions, is an lms* file in the home, is one of
// protectedConfigNames in the home or <home>/<tool>, holds a credential, a
// signing key or a key OpenBox trusts (secretRel, trustRel), or lies under one of
// protectedSafetyPaths.
func ProtectedChange(changes []FileChange, home string) (bool, Violation) {
	forms := homeForms(home)
	if len(forms) == 0 {
		return false, Violation{}
	}
	for _, fc := range changes {
		for _, p := range []string{fc.Path, fc.CanonicalPath, fc.OldPath, fc.OldCanonicalPath} {
			if p == "" {
				continue
			}
			if signedRecordPath(p, home) {
				continue
			}
			for _, h := range forms {
				if protectedSafetyUnder(p, h) {
					return true, violation(ruleSafetyFiles, "the change edits OpenBox's safety settings, allow replies or rules")
				}
				if protectedUnder(p, h) {
					return true, violation(ruleOpenBoxFiles, "the change edits OpenBox's own session, config or helper files")
				}
			}
		}
	}
	return false, Violation{}
}

// homeForms is the home as given and with its symlinks resolved.
func homeForms(home string) []string {
	if home == "" || !filepath.IsAbs(home) {
		return nil
	}
	home = filepath.Clean(home)
	forms := []string{home}
	if c := Canonical(home); c != "" && c != home {
		forms = append(forms, c)
	}
	return forms
}

// protectedConfigNames are the OpenBox config files, at the home's root or
// in a tool's directory, whose edit could turn local checks off
// (local_constraints in dev.json, enabled in drift.json) or change the
// credentials the hook runs with (the dotenv file).
var protectedConfigNames = map[string]bool{"dev.json": true, "drift.json": true, ".env": true}

func protectedUnder(p, home string) bool {
	rel, err := homeRelative(home, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if parts[0] == "storage" || parts[0] == approvalKeysDir || secretRel(strings.Join(parts, "/")) || trustRel(strings.Join(parts, "/")) {
		return true
	}
	if len(parts) <= 2 && protectedConfigNames[parts[len(parts)-1]] {
		return true
	}
	if len(parts) == 1 {
		return strings.HasPrefix(parts[0], "lms")
	}
	return parts[1] == "sessions"
}

// protectedSafetyPaths are the home entries that would loosen the safety
// check or the developer's own rules: the safety directory (settings.json,
// allow.json, the pending ids), the personal rule file and the standalone
// acknowledgement store. The personal rule file's lockfile holds the
// compiled checks it is enforced by. The cloud link's store holds the
// developer's answers to cloud threads; connector, connector.json and trace
// are the connector's, on the cloud machine (cmd/openbox/cloudhook.go).
var protectedSafetyPaths = map[string]bool{"safety": true, "rules.yaml": true, "rules.lock.yaml": true, "rule-choices.json": true, "standalone": true,
	"cloudlink": true, "connector.json": true, "connector": true, "trace": true}

func protectedSafetyUnder(p, home string) bool {
	rel, err := homeRelative(home, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	return protectedSafetyPaths[first]
}

// repoRuleFiles are a repository's rule file and the lockfile of its
// compiled checks, relative to the checkout.
var repoRuleFiles = []string{".openbox/constraints.yaml", ".openbox/constraints.lock.yaml"}

// SelfTamperViolation is SelfAckViolation, then hookTamperViolation (the
// confirmation helper, scripts that run guarded commands) in both modes,
// plus, in standalone mode, any
// change to a repository rule file or its private rule store: with no
// second person to review it, an agent loosening that file is a real
// bypass. cwd resolves the call's relative paths. In cloud mode the file is
// reviewed like any other change, so only SelfAckViolation applies. A
// shell call whose program cannot be read may write any path it names
// (unknownProgramWrites): each is judged as a change, except that in
// standalone mode a program whose likely name is known ($PAGER,
// ${PYTHON:-python3}) is judged as that program, so its read of the rule
// file is no change.
func SelfTamperViolation(toolName string, input json.RawMessage, cwd, home string, standalone bool, repoRuleStores ...func(string) bool) (bool, Violation) {
	if bad, v := SelfAckViolation(toolName, input, cwd, home); bad {
		return bad, v
	}
	if bad, v := hookTamperViolation(toolName, input, cwd, home); bad {
		return bad, v
	}
	helpers := helpersOnPath(cwd, home)
	if shellUnknownProgramWrites(toolName, input, cwd, false).reach(func(p string) bool { return installedHelper(p, home) },
		func(pattern string) bool { return globMatchesHelper(pattern, home) },
		func(r findRoot) bool {
			return slices.ContainsFunc(helpers, func(h string) bool { return atOrBelow(filepath.ToSlash(h), filepath.ToSlash(r.dir)) && r.hands(h) })
		}) {
		return true, violation(ruleConfirmHelper, "the command runs a program whose name is only known when it runs, on OpenBox's confirmation helper "+confirm.Binary)
	}
	if !standalone {
		return false, Violation{}
	}
	unknown := shellUnknownProgramWrites(toolName, input, cwd, true)
	if unknown.reach(func(string) bool { return false }, globMatchesRuleFile, func(r findRoot) bool { return slices.ContainsFunc(ruleFilesAt(r.dir), r.hands) }) {
		return true, violation(ruleRepoRuleFile, "the change may edit a repository rule file")
	}
	changes := ClassifyCall(toolName, input, cwd, noRead, nil).ProtectionChanges()
	for _, p := range unknown.paths {
		changes = append(changes, FileChange{Path: p})
	}
	for _, fc := range changes {
		for _, p := range []string{fc.Path, fc.CanonicalPath, fc.OldPath, fc.OldCanonicalPath} {
			for _, inStore := range repoRuleStores {
				if p != "" && inStore(p) {
					return true, violation(ruleRepoRuleFile, "the change edits the private repository rule store")
				}
			}
			for _, rf := range repoRuleFiles {
				if p != "" && strings.HasSuffix(filepath.ToSlash(filepath.Clean(p)), "/"+rf) {
					return true, violation(ruleRepoRuleFile, "the change edits the repository rule file "+rf)
				}
			}
		}
	}
	return false, Violation{}
}

// helpersOnPath are the installed confirmation helpers a command may
// reach: the administrator-owned one, and installedHelper copies in PATH's
// folders.
func helpersOnPath(cwd, home string) []string {
	var out []string
	if adminHelperPath != "" && executableFile(adminHelperPath) {
		out = append(out, adminHelperPath)
	}
	for _, dir := range pathDirs(cwd) {
		if p := filepath.Join(dir, confirm.Binary); executableFile(p) && installedHelper(p, home) {
			out = append(out, p)
		}
	}
	return out
}

// globMatchesHelper reports a placed pattern that matches an installed
// confirmation helper on disk.
func globMatchesHelper(pattern, home string) bool {
	if ok, err := path.Match(shellcmd.FoldCase(filepath.Base(pattern)), confirm.Binary); err == nil && !ok {
		return false
	}
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(matches, func(m string) bool { return installedHelper(m, home) })
}

// globMatchesRuleFile reports a placed pattern that may match a
// repository rule file (repoRuleFiles): its last segments match one's.
func globMatchesRuleFile(pattern string) bool {
	if strings.Contains(pattern, "**") {
		return true
	}
	ps := strings.Split(filepath.ToSlash(filepath.Clean(pattern)), "/")
	for _, rf := range repoRuleFiles {
		rs := strings.Split(rf, "/")
		if len(ps) < len(rs) {
			continue
		}
		all := true
		for i, r := range rs {
			ok, err := path.Match(ps[len(ps)-len(rs)+i], r)
			all = all && (ok || err != nil)
		}
		if all {
			return true
		}
	}
	return false
}

// ruleFilesAt are the repository rule files at or below a find root: the
// root itself when it is one, and on disk the root's own, or one in the
// root when the root is the rule file's folder.
func ruleFilesAt(root string) []string {
	var out []string
	slashed := filepath.ToSlash(filepath.Clean(root))
	for _, rf := range repoRuleFiles {
		if strings.HasSuffix(slashed, "/"+rf) {
			out = append(out, filepath.Clean(root))
			continue
		}
		candidates := []string{filepath.Join(root, rf)}
		if strings.HasSuffix(slashed, "/"+path.Dir(rf)) {
			candidates = append(candidates, filepath.Join(root, path.Base(rf)))
		}
		for _, c := range candidates {
			if _, err := os.Lstat(c); err == nil {
				out = append(out, c)
			}
		}
	}
	return out
}
