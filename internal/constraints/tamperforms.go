package constraints

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/confirm"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// The forms of self-tamper the obvious doors miss: an openbox command run
// through an inline interpreter's argument list, a command name built from
// variables or decoded from base64, and a script file the agent wrote or
// runs. Each is still friction rather than proof: an agent running as the
// developer can find a form none of these recognise, which is why the CLI
// asks for a confirmation the agent cannot give.

var (
	// listFormOpenbox is openbox named as the first element of an argument
	// list (Python, Node, Ruby): ['openbox', 'safety', 'preset', 'relaxed'],
	// or as the program before one: spawnSync('openbox', ['uninstall']).
	listFormOpenbox = regexp.MustCompile(`(?i)['"](?:[^'"\s]*[/\\])?openbox(?:\.(?:exe|cmd|bat|com))?['"]((?:\s*,\s*\[?\s*['"][^'"]*['"])*)`)
	listFormElement = regexp.MustCompile(`['"]([^'"]*)['"]`)
	// decoderWord is a program or call that turns encoded text back into a
	// command.
	decoderWord = regexp.MustCompile(`\b(?:base64|base32|b64decode|atob|xxd|uudecode|openssl)\b|Buffer\.from\(`)
	// base64Token is a run long enough to hide a command.
	base64Token = regexp.MustCompile(`[A-Za-z0-9+/]{12,}={0,2}`)
	// quoteChars are removed to read a command whose name was split by
	// quoting (open''box) inside a string the parser does not reach.
	quoteChars = strings.NewReplacer(`'`, "", `"`, "", `\`, "")
)

// decoders are the programs whose output, run as a command, is a decoded
// payload.
var decoders = []string{"base64", "base32", "xxd", "uudecode", "openssl"}

// evasiveSelfAck reports a guarded openbox command hidden from the parser
// and the text patterns: in a list-form argument vector, behind quotes the
// parser does not remove, under a command name it cannot read, or in a
// base64 payload the command decodes.
//
// In throwaway homes (homesOf) a name it cannot read refuses only an
// install verb, which reaches past any home.
func evasiveSelfAck(script, sessionText string, p shellcmd.Parsed, homes throwaway) Violation {
	if v := listFormSelfAck(script); v.hit() {
		return v
	}
	if unquoted := quoteChars.Replace(sessionText); quoteChars.Replace(script) != script {
		if v := sessionVerbText(unquoted); v.hit() {
			return v
		}
		switch {
		case selfAckInstallCommand.MatchString(unquoted):
			return violation(ruleInstallCommands, whyInstallVerb)
		case selfAckRulesWrite.MatchString(unquoted):
			return violation(ruleRulesWrite, whyRulesWrite)
		}
	}
	for _, c := range p.Calls {
		if len(c.Argv) == 0 || c.NameLiteral() {
			continue
		}
		for _, sub := range c.Substitutions[0] {
			if slices.Contains(decoders, sub) {
				return violation(ruleHiddenCommands, "the command runs a decoded payload as a command")
			}
		}
		if verb, literal := openboxVerb(c); literal && (selfAckInstallVerbs[verb] || !homes.homes && (selfAckSessionVerbs[verb] || verb == "config" || verb == "rules")) {
			return violation(ruleHiddenCommands, "the command runs a program whose name cannot be read with the OpenBox verb `"+verb+"`")
		}
	}
	return decodedSelfAck(script)
}

// decodedSelfAck reports text that decodes a base64 payload holding a
// guarded openbox command.
func decodedSelfAck(text string) Violation {
	if !decoderWord.MatchString(text) {
		return Violation{}
	}
	for _, tok := range base64Token.FindAllString(text, 16) {
		decoded, ok := decodeBase64(tok)
		if !ok || !strings.Contains(decoded, "openbox") {
			continue
		}
		if v := guardedText(decoded); v.hit() {
			return v.within("the command decodes and runs an OpenBox command")
		}
	}
	return Violation{}
}

// guardedText is the text-only check of a decoded or embedded command.
func guardedText(text string) Violation {
	if v := sessionVerbText(text, quoteChars.Replace(text)); v.hit() {
		return v
	}
	switch {
	case selfAckInstallCommand.MatchString(text), selfAckInstallCommand.MatchString(quoteChars.Replace(text)):
		return violation(ruleInstallCommands, whyInstallVerb)
	case selfAckRulesWrite.MatchString(text), selfAckRulesWrite.MatchString(quoteChars.Replace(text)):
		return violation(ruleRulesWrite, whyRulesWrite)
	}
	return listFormSelfAck(text)
}

// listFormSelfAck finds openbox as the head of an argument list and judges
// the list as the parser judges a call.
func listFormSelfAck(text string) Violation {
	for _, m := range listFormOpenbox.FindAllStringSubmatch(text, -1) {
		argv := []string{"openbox"}
		for _, e := range listFormElement.FindAllStringSubmatch(m[1], -1) {
			argv = append(argv, e[1])
		}
		// execvp(prog, [argv0, args...]) names the program twice: the
		// program, then an argv[0] that is openbox or anything at all. The
		// verb is the first word that is not a flag and not the program's own
		// name, and the one after it is read too, for an argv[0] that is not.
		var verbs []string
		for _, a := range argv[1:] {
			if !strings.HasPrefix(a, "-") && shellcmd.NormalName(a) != "openbox" {
				verbs = append(verbs, a)
			}
		}
		verb := ""
		for i := 0; i < len(verbs) && i < 2; i++ {
			if selfAckInstallVerbs[verbs[i]] || selfAckSessionVerbs[verbs[i]] || verbs[i] == "rules" {
				verb, argv = verbs[i], append([]string{"openbox"}, verbs[i:]...)
				break
			}
		}
		if verb == "" && len(verbs) > 0 {
			verb = verbs[0]
		}
		switch {
		case selfAckInstallVerbs[verb]:
			return violation(ruleInstallCommands, whyInstallVerb)
		case selfAckSessionVerbs[verb] && !protectedCommandRoute(argv[1:]).HookRead:
			return sessionCommandViolation(verb, argv[1:])
		case verb == "rules" && writesRules(argv):
			return violation(ruleRulesWrite, whyRulesWrite)
		}
	}
	return Violation{}
}

// decodeBase64 decodes tok as standard or URL base64, padded or not, and
// accepts only printable text.
func decodeBase64(tok string) (string, bool) {
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		b, err := enc.DecodeString(tok)
		if err != nil {
			continue
		}
		for _, r := range string(b) {
			if r < 0x20 && r != '\n' && r != '\t' && r != '\r' {
				return "", false
			}
		}
		return string(b), true
	}
	return "", false
}

// hookTamperViolation reports, in both modes, a call that would replace the
// confirmation helper, write a script that runs a guarded openbox command,
// or run such a script. cwd resolves relative paths.
func hookTamperViolation(toolName string, input json.RawMessage, cwd, home string) (bool, Violation) {
	for _, fc := range ClassifyCall(toolName, input, cwd, noRead, nil).ProtectionChanges() {
		for _, p := range []string{fc.Path, fc.CanonicalPath, fc.OldPath, fc.OldCanonicalPath} {
			if p != "" && installedHelper(p, home) {
				return true, violation(ruleConfirmHelper, "the change replaces OpenBox's confirmation helper "+confirm.Binary)
			}
		}
		if len(fc.Added) > 0 && runsUnasked(fc.Path) {
			if v := scriptContentViolation(fc.Path, fc.Added, home); v.hit() {
				return true, v.within("the change writes a script that would change OpenBox")
			}
			if v := zshScriptViolation(fc.Path, fc.Added, home); v.hit() {
				return true, v.within("the change writes a script that would change OpenBox")
			}
		}
	}
	if !isShellTool(toolName) {
		return false, Violation{}
	}
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return false, Violation{}
	}
	script, ok := shellScript(in)
	if !ok {
		return false, Violation{}
	}
	userHome, _ := os.UserHomeDir()
	return runsGuardedScript(script, cwd, userHome, home)
}

// installedHelper reports the confirmation helper's installed copy: a file
// named openbox-confirm beside an openbox binary (the CLI's own directory) or
// in the OpenBox home. A helper in a build directory is not it.
func installedHelper(p, home string) bool {
	if filepath.Base(p) != confirm.Binary {
		return false
	}
	dir := filepath.Dir(p)
	if fi, err := os.Stat(filepath.Join(dir, "openbox")); err == nil && !fi.IsDir() {
		return true
	}
	for _, h := range homeForms(home) {
		if rel, err := homeRelative(h, dir); err == nil && !strings.HasPrefix(rel, "..") {
			return true
		}
	}
	return false
}

// shellCwd is the directory a shell tool's command runs in: Muse's bash
// tool takes an optional workdir relative to the session's.
func shellCwd(in map[string]any, cwd string) string {
	wd, _ := in["workdir"].(string)
	if wd == "" {
		return cwd
	}
	abs, err := absolute(cwd, wd)
	if err != nil {
		return ""
	}
	return abs
}

// pathsFoldCase reports a platform whose default file systems ignore letter
// case (APFS, NTFS), where Run.SH and run.sh name the same file.
var pathsFoldCase = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

// foldPath is p as the file system compares it.
func foldPath(p string) string {
	if pathsFoldCase {
		return strings.ToLower(p)
	}
	return p
}

// shellRecall is an expansion that repeats words of an earlier command or
// of the command line ($_, ${_}, ${!name}, $BASH_COMMAND, $BASH_ARGV, ...),
// the one way a flat command carries a word to a later call without writing
// it anywhere.
var shellRecall = regexp.MustCompile(`\$\{?_|\$\{!|BASH_[A-Z]`)

// stateBuiltins change what later commands run, where their output goes,
// or what variables hold, beyond what the parser follows: a command that
// uses one never has its words set aside as content (splitShellText).
var stateBuiltins = map[string]bool{
	"exec": true, "trap": true, "alias": true, "unalias": true, "hash": true, "enable": true,
	"history": true, "fc": true, "source": true, ".": true, "shopt": true, "set": true,
	"pushd": true, "popd": true, "read": true, "mapfile": true, "readarray": true, "printf": true,
	"getopts": true, "declare": true, "typeset": true, "local": true, "readonly": true, "export": true,
	"builtin": true, "command": true, "eval": true, "bind": true,
}

// scriptNames are files whose content runs as commands without the agent
// running them as a script: make and just files and package.json (a build
// runner reads them), and the startup files a shell (or direnv) runs on its
// own.
var scriptNames = []string{"Makefile", "makefile", "GNUmakefile", "justfile", "Justfile", "package.json",
	".zshrc", ".zshenv", ".zprofile", ".zlogin", ".bashrc", ".bash_profile", ".bash_login", ".profile", ".envrc"}

// gitRunsCommands reports a file git runs commands from: a hook, or the
// repository config, whose aliases and helpers run shell commands.
func gitRunsCommands(p string) bool {
	s := filepath.ToSlash(p)
	return strings.Contains(s, "/.git/hooks/") || strings.HasSuffix(s, "/.git/config")
}

// runsUnasked reports a file whose content runs without the agent running
// it as a script: a startup file, a build runner's file, a git hook or the
// repository config (scriptNames, gitRunsCommands). Writing one is judged
// by what it would run. Any other script (by extension or #! line) is
// judged when a command runs it (runsGuardedScript): writing a script that
// names OpenBox's commands changes nothing of OpenBox's.
func runsUnasked(p string) bool {
	return slices.Contains(scriptNames, filepath.Base(p)) || gitRunsCommands(p)
}

// shells run their first operand as a script.
var scriptShells = []string{"sh", "bash", "zsh", "dash", "ksh", "fish"}

// scriptInterpreters run a script file named as their first operand.
var scriptInterpreters = regexp.MustCompile(`^(?:python[0-9.]*|node|nodejs|ruby|perl|php|bun|deno|lua)$`)

// maxScriptRead bounds a script the guard reads before it runs.
const maxScriptRead = 256 << 10

// runsGuardedScript reports a command that runs a script file whose content
// would run a guarded openbox command: `sh setup.sh`, `bash -e setup.sh`,
// `source x`, `./x`, `python3 -u x.py`, `sh < x`, `cat x | sh`.
func runsGuardedScript(script, cwd, userHome, home string) (bool, Violation) {
	p := shellcmd.Parse(script, cwd, userHome)
	for _, c := range p.Calls {
		dir := c.Cwd
		if dir == "" {
			dir = cwd
		}
		for _, file := range scriptsRun(c, p.Calls) {
			abs, err := absolute(dir, file)
			if err != nil {
				continue
			}
			body, ok := readScript(abs)
			if !ok {
				continue
			}
			// A shell script is read as the commands it runs; other program
			// source by its whole text, as OpenBox cannot read where it
			// writes.
			if runsInShell(c, abs, body) {
				first, _, _ := strings.Cut(body, "\n")
				if v := zshEqualsSelfAck(body, zshRunsScript(c, first), "", home); v.hit() {
					return true, v.within("the command runs a script that would change OpenBox")
				}
				if v := selfAckScript(body, "", home); v.hit() {
					return true, v.within("the command runs a script that would change OpenBox")
				}
				continue
			}
			switch v, seen := programSelfAck(body, home); {
			case seen:
				return true, v.within("the command runs a script that would change OpenBox")
			case v.hit():
				return true, v.opaque("the script the command runs")
			}
		}
	}
	return false, Violation{}
}

// runsInShell reports that the script file at path, which c runs, is read by
// a shell and not by another interpreter.
func runsInShell(c shellcmd.Call, path, body string) bool {
	return slices.Contains(scriptShells, c.Name) || c.Name == "source" || c.Name == "." ||
		!scriptInterpreters.MatchString(c.Name) && shellFamily(path, strings.SplitN(body, "\n", 2))
}

// zshRunsScript reports a script file the call c runs in zsh: run by zsh
// itself, sourced into the command's shell (zsh, unless a shell that is
// not zsh runs the call), or run by its path with a #! line that names zsh.
// A file with no #! line that zsh runs by its path goes to sh.
func zshRunsScript(c shellcmd.Call, firstLine string) bool {
	switch {
	case strings.HasPrefix(c.Name, "zsh"):
		return true
	case c.Name == "source" || c.Name == ".":
		return !slices.ContainsFunc(c.Wrappers, func(w string) bool {
			name, _, _ := strings.Cut(w, " ")
			return slices.Contains(scriptShells, name) && name != "zsh"
		})
	case slices.Contains(scriptShells, c.Name) || scriptInterpreters.MatchString(c.Name):
		return false
	}
	return zshShebang(firstLine)
}

// inlineShellFlag makes a shell run its command-line argument rather than
// a script file (-c, also combined: -ec); inlineInterpreterFlag does the
// same for an interpreter (-c, -e, -m, -p, -r, -E, --eval, --print).
var (
	inlineShellFlag       = regexp.MustCompile(`^-[A-Za-z]*c[A-Za-z]*$`)
	inlineInterpreterFlag = regexp.MustCompile(`^(?:-[A-Za-z]*[cemprE][A-Za-z]*|--(?:eval|print))$`)
)

// scriptsRun are the script files a call runs: the first operand of a shell
// or interpreter (whatever its other flags) or of source and ., a program
// named by path, or, for a shell or interpreter given no script operand,
// the file it reads on stdin (`sh < x`, `cat x | sh`).
func scriptsRun(c shellcmd.Call, calls []shellcmd.Call) []string {
	if !c.NameLiteral() {
		return nil
	}
	if c.Name == "eval" {
		return substitutedScripts(c, calls)
	}
	if c.Name == "make" || c.Name == "gmake" {
		// make -f <file> runs the recipes of the file named.
		var files []string
		for i := 1; i < len(c.Argv); i++ {
			switch a := c.Argv[i]; {
			case (a == "-f" || a == "--file" || a == "--makefile") && i+1 < len(c.Argv):
				files = append(files, c.Argv[i+1])
				i++
			case strings.HasPrefix(a, "-f") && len(a) > 2 && !strings.HasPrefix(a, "--"):
				files = append(files, a[2:])
			case strings.HasPrefix(a, "--file=") || strings.HasPrefix(a, "--makefile="):
				_, v, _ := strings.Cut(a, "=")
				files = append(files, v)
			}
		}
		return files
	}
	runner := slices.Contains(scriptShells, c.Name) || scriptInterpreters.MatchString(c.Name)
	if !runner && c.Name != "source" && c.Name != "." {
		if strings.Contains(c.Argv[0], "/") {
			return []string{c.Argv[0]}
		}
		return nil
	}
	inline := inlineInterpreterFlag
	if slices.Contains(scriptShells, c.Name) {
		inline = inlineShellFlag
	}
	for f := range c.Flags {
		// The parser keys a shell's flags by name (c for -c).
		if runner && (inline.MatchString(f) || inline.MatchString("-"+f)) {
			// An inline program read from a file: sh -c "$(cat f)".
			return substitutedScripts(c, calls)
		}
	}
	for i, op := range c.Operands {
		if op == "--" {
			continue
		}
		if op != "-" && c.OperandLiteral(i) {
			return []string{op}
		}
		break
	}
	if !runner {
		return nil
	}
	var out []string
	for _, r := range c.Redirects {
		if r.Op == "<" && r.Literal && (r.Fd == "" || r.Fd == "0") {
			out = append(out, r.Target)
		}
	}
	if from := c.PipeFrom; from != nil && from.NameLiteral() && from.Name == "cat" {
		for i, op := range from.Operands {
			if from.OperandLiteral(i) && op != "-" {
				out = append(out, op)
			}
		}
	}
	return out
}

// substitutedScripts are the files a command substitution feeds to c as
// code (eval "$(cat f)", sh -c "$(<f)", bash -c "$(head f)"): when c has a
// substitution, the files the script reads with cat, head, tail, sed or a
// bare < redirect (the substitution's own call is one of calls). A sed
// program or a line count among the operands is no file and reads as none.
func substitutedScripts(c shellcmd.Call, calls []shellcmd.Call) []string {
	if len(c.Substitutions) == 0 {
		return nil
	}
	var out []string
	for _, in := range calls {
		switch {
		case len(in.Argv) == 0:
			for _, r := range in.Redirects {
				if r.Op == "<" && r.Literal {
					out = append(out, r.Target)
				}
			}
		case in.NameLiteral() && slices.Contains([]string{"cat", "head", "tail", "sed"}, in.Name):
			for i, op := range in.Operands {
				if in.OperandLiteral(i) && op != "-" {
					out = append(out, op)
				}
			}
		}
	}
	return out
}

// readScript reads a text file of at most maxScriptRead bytes, through the
// bounded regular-file reader: the agent chooses the path, and a FIFO or
// device it swaps in never blocks the hook.
func readScript(p string) (string, bool) {
	b, err := ReadRegular(p, maxScriptRead)
	if err != nil || bytes.IndexByte(b[:min(len(b), 8192)], 0) >= 0 {
		return "", false
	}
	return string(b), true
}
