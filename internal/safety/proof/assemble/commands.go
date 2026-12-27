package assemble

import (
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/pwshscript"
)

// The PowerShell commands that run their arguments: as script text, or as a
// program and its arguments.
var (
	evaluators = []string{"iex", "invoke-expression", "cmd", "powershell", "pwsh"}
	starters   = []string{"start-process", "saps", "start"}
	aliasers   = []string{"set-alias", "new-alias", "sal", "nal"}
)

// maxCommandDepth bounds script text inside script text.
const maxCommandDepth = 8

// runsArguments matches a POSIX script that runs an argument given to it.
var runsArguments = regexp.MustCompile(`(?:^|[;&|({\n]|\b(?:exec|eval|command|then|do|else|sudo|env)\b)\s*["']?\$\{?[0-9@*]|\beval\b`)

// ShellScripts lists what each nested POSIX shell of a PowerShell script runs:
// the text of its -c option, or the whole call when that text runs the
// arguments after it or there is none.
func ShellScripts(script string) []string {
	var out []string
	for _, shell := range []string{"bash", "sh", "zsh"} {
		for _, call := range ProgramCalls(script, shell) {
			words := splitShell(call, " \t\r")
			at := slices.IndexFunc(words, func(w string) bool {
				return strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && strings.HasSuffix(w, "c")
			})
			if at > 0 && at+1 < len(words) {
				if text := unquoted(words[at+1]); !runsArguments.MatchString(text) {
					call = text
				}
			}
			out = append(out, call)
		}
	}
	return out
}

type programReader struct {
	program string
	names   []string // aliases of the program that the script makes
	vars    map[string]string
	calls   []string
	facts   ScriptFacts
}

// ScriptFacts is what a PowerShell script runs or sets beside its commands.
type ScriptFacts struct {
	// Files are the script files it runs, as it names them.
	Files []string
	// Encoded are its encoded commands, decoded.
	Encoded []string
	// Env names the environment variables it sets, in capital letters.
	Env []string
}

// ReadScript lists what a PowerShell script runs from a file or from encoded
// text, and the environment variables that it sets. It opens no file. Encoded
// text that is only known when the script runs is not listed.
func ReadScript(script string) ScriptFacts {
	r := programReader{vars: map[string]string{}}
	r.read(joinedLines(script), 0)
	return r.facts
}

// joinedLines is the script with its comments, continued lines and escapes
// removed.
func joinedLines(script string) string {
	return withoutComments(strings.NewReplacer("`\r\n", " ", "`\n", " ", "`", "").Replace(script))
}

// ProgramCalls lists each call of program in a PowerShell script, as the
// program's name and its arguments. It follows variables, aliases, blocks and
// commands that run text. A program named in text that is only printed,
// searched or written is not a call.
func ProgramCalls(script, program string) []string {
	script = joinedLines(script)
	if !strings.Contains(strings.ToLower(script), program) {
		return nil
	}
	r := programReader{program: program, vars: map[string]string{}}
	r.read(script, 0)
	slices.Sort(r.calls)
	return slices.Compact(r.calls)
}

func (r *programReader) read(script string, depth int) {
	if depth > maxCommandDepth {
		if r.program == "" {
			return
		}
		// Text this deep is read as a call wherever it names the program.
		if at := strings.Index(strings.ToLower(script), r.program); at >= 0 {
			r.calls = append(r.calls, r.program+script[at+len(r.program):])
		}
		return
	}
	before := ""
	for _, part := range splitShell(withoutAnd(script), ";\n|") {
		// The call operator runs what follows it. Without it, a variable or a
		// text at the start of a statement is a value, and runs nothing.
		invoked := strings.HasPrefix(part, "&")
		for _, statement := range splitShell(part, "&") {
			value := !invoked && isValue(statement)
			invoked = true
			statement = expandVars(statement, r.vars)
			if slices.Contains(evaluators, programName(statement)) {
				r.read(unquoted(before), depth+1) // it runs the text piped to it
			}
			before = statement
			if name, text, ok := assignment(statement); ok {
				if len(text) <= maxVariableText {
					r.vars[name] = text
				}
				if env, ok := strings.CutPrefix(name, "env:"); ok {
					r.sets(env)
				}
				_, assigned, _ := strings.Cut(part, "=")
				_, statement, _ = strings.Cut(statement, "=")
				value = isValue(assigned)
			}
			if args := methodArguments(statement, "setenvironmentvariable"); len(args) > 1 {
				r.sets(unquoted(args[0]))
			}
			words := splitShell(statement, " \t\r")
			for _, w := range words {
				for _, inner := range nestedCode(w) {
					r.read(inner, depth+1)
				}
			}
			if !value {
				r.command(words, depth)
			}
		}
	}
}

// isValue reports a statement that PowerShell shows instead of running.
func isValue(statement string) bool {
	statement = strings.TrimSpace(statement)
	if rest, ok := strings.CutPrefix(strings.ToLower(statement), "return "); ok {
		statement = strings.TrimSpace(rest)
	}
	return statement != "" && strings.IndexByte(`$"'`, statement[0]) >= 0
}

// withoutAnd puts a statement separator in place of each && outside quotes.
func withoutAnd(script string) string {
	code := blankQuotes(script)
	b := []byte(script)
	for i := 0; i+1 < len(code); i++ {
		if code[i] == '&' && code[i+1] == '&' {
			b[i], b[i+1] = ';', ';'
			i++
		}
	}
	return string(b)
}

func (r *programReader) command(words []string, depth int) {
	for len(words) > 0 && slices.Contains([]string{"return", ".", "sudo", "gsudo", "wsl"}, strings.ToLower(words[0])) {
		words = words[1:]
	}
	if len(words) == 0 {
		return
	}
	name, args := programName(words[0]), words[1:]
	if strings.HasSuffix(name, ".ps1") {
		r.facts.Files = append(r.facts.Files, unquoted(words[0]))
	}
	r.setting(name, args)
	switch {
	case r.runs(words[0]):
		if len(args) > 0 && args[0][0] == '@' {
			// The list is not known, so its first word is an open one.
			args = append([]string{"$" + args[0][1:]}, args[1:]...)
		}
		r.calls = append(r.calls, strings.Join(append([]string{r.program}, withoutRedirects(args)...), " "))
	case slices.Contains(aliasers, name):
		var pair []string
		for _, w := range args {
			if !strings.HasPrefix(w, "-") {
				pair = append(pair, programName(w))
			}
		}
		if len(pair) > 1 && (pair[1] == r.program || slices.Contains(r.names, pair[1])) {
			r.names = append(r.names, pair[0])
		}
	case slices.Contains(evaluators, name):
		r.evaluates(name, args, depth)
	case slices.Contains(starters, name):
		r.started(args, depth)
	}
}

func (r *programReader) evaluates(name string, args []string, depth int) {
	if text, ok := encodedCommand(name, args); ok {
		r.facts.Encoded = append(r.facts.Encoded, text)
	} else if code := evaluated(name, args); code != "" {
		r.read(code, depth+1)
	}
}

func (r *programReader) sets(name string) {
	r.facts.Env = append(r.facts.Env, strings.ToUpper(name))
}

// setting reads a command that sets an environment variable: a cmdlet on the
// env: drive, setx, or set in the command prompt.
func (r *programReader) setting(name string, args []string) {
	var words []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			words = append(words, unquoted(a))
		}
	}
	if len(words) == 0 {
		return
	}
	switch name {
	case "set-item", "si", "new-item", "ni", "set-content", "sc":
		for _, w := range words {
			if len(w) > 4 && strings.EqualFold(w[:4], "env:") {
				r.sets(strings.TrimLeft(w[4:], `\/`))
				return
			}
		}
	case "setx":
		r.sets(words[0])
	case "set":
		if key, _, ok := strings.Cut(words[0], "="); ok {
			r.sets(key)
		}
	}
}

// isPowerShell reports the program name of a PowerShell host.
func isPowerShell(name string) bool { return name == "powershell" || name == "pwsh" }

// hostOption reports a PowerShell host option. The host takes any start of its
// name, with a dash or a slash.
func hostOption(word, option string) bool {
	return len(word) > 1 && strings.IndexByte("-/", word[0]) >= 0 && strings.HasPrefix(option, strings.ToLower(word[1:]))
}

// encodedCommand is the decoded text of the encoded command that the host
// runs. An option before it can take a value, which is not an option itself.
func encodedCommand(name string, args []string) (string, bool) {
	if !isPowerShell(name) {
		return "", false
	}
	for i := 0; i+1 < len(args); i++ {
		if hostOption(args[i], "command") || hostOption(args[i], "file") {
			break
		}
		if hostOption(args[i], "encodedcommand") || hostOption(args[i], "ec") {
			return pwshscript.DecodeEncodedCommand(unquoted(args[i+1]))
		}
	}
	return "", false
}

// evaluated is the script text that an evaluator's arguments hold. It starts
// at the first word that is not an option. Later words are part of the script
// as they are written, so a quoted one is data there too.
func evaluated(name string, args []string) string {
	for i := 0; i < len(args); i++ {
		w := strings.ToLower(args[i])
		switch {
		case isPowerShell(name) && hostOption(w, "file"):
			if i+1 < len(args) {
				return "& " + args[i+1] // its arguments are data
			}
			return ""
		case slices.Contains([]string{"-executionpolicy", "-ep", "-ex", "-windowstyle", "-w", "-version", "-workingdirectory", "-wd", "-inputformat", "-outputformat", "-configurationname"}, w):
			i++
			continue
		case strings.HasPrefix(w, "-") || name == "cmd" && strings.HasPrefix(w, "/"):
			continue
		}
		code := strings.Join(args[i:], " ")
		if len(args[i:]) == 1 {
			code = unquoted(code)
		}
		if name == "cmd" {
			code = "& " + code // a quoted name is a program there
		}
		return code
	}
	return ""
}

// started reads Start-Process, whose arguments can be one text or a list.
func (r *programReader) started(args []string, depth int) {
	var words []string
	for i := 0; i < len(args); i++ {
		switch w := strings.ToLower(args[i]); {
		case slices.Contains([]string{"-windowstyle", "-verb", "-workingdirectory", "-redirectstandardoutput", "-redirectstandarderror", "-redirectstandardinput"}, w):
			i++
		case len(w) > 1 && w[0] == '-' && w[1] >= 'a' && w[1] <= 'z':
		default:
			for _, part := range splitShell(strings.Trim(args[i], "@()"), ",") {
				words = append(words, unquoted(part))
			}
		}
	}
	if len(words) == 0 {
		return
	}
	if name := programName(words[0]); r.runs(words[0]) {
		words[0] = r.program
		r.calls = append(r.calls, strings.Join(words, " "))
	} else if isPowerShell(name) {
		// A list of arguments reaches the host as one line.
		r.evaluates(name, splitShell(strings.Join(words[1:], " "), " \t\r"), depth)
	}
}

// runs reports a command word that starts the program.
func (r *programReader) runs(word string) bool {
	if r.program == "" {
		return false
	}
	name := programName(word)
	if name == r.program || slices.Contains(r.names, name) {
		return true
	}
	lookup := strings.ToLower(word)
	return strings.HasPrefix(word, "(") && strings.Contains(lookup, r.program) &&
		(strings.Contains(lookup, "get-command") || strings.Contains(lookup, "gcm "))
}

// programName is the folded name of a command word, with no folder, quotes or
// extension.
func programName(word string) string {
	name := strings.ToLower(strings.Trim(word, `"'`))
	name = name[strings.LastIndexAny(name, `\/`)+1:]
	for _, ext := range []string{".exe", ".cmd", ".bat", ".com"} {
		name = strings.TrimSuffix(name, ext)
	}
	return name
}

// unquoted is the text of a word that is one quoted string, or the word.
func unquoted(word string) string {
	if n := len(word); n > 1 && (word[0] == '"' || word[0] == '\'') && word[n-1] == word[0] {
		return word[1 : n-1]
	}
	return word
}

// nestedCode is the code that a word holds: the inside of its brackets, and
// of each expression in double quoted text.
func nestedCode(word string) []string {
	if strings.HasPrefix(word, `"`) {
		if at := strings.Index(word, "$("); at >= 0 {
			if end := strings.LastIndexByte(word, ')'); end > at {
				return []string{word[at+2 : end]}
			}
		}
		return nil
	}
	var out []string
	code := blankQuotes(word)
	depth, start := 0, 0
	for i := 0; i < len(code); i++ {
		switch code[i] {
		case '(', '{':
			if depth == 0 {
				start = i + 1
			}
			depth++
		case ')', '}':
			if depth--; depth == 0 {
				out = append(out, word[start:i])
			}
			depth = max(depth, 0)
		}
	}
	return out
}

// withoutRedirects drops the words that send a command's output elsewhere.
func withoutRedirects(words []string) []string {
	var out []string
	for i := 0; i < len(words); i++ {
		code := blankQuotes(words[i])
		if !strings.Contains(code, ">") {
			out = append(out, words[i])
			continue
		}
		if strings.HasSuffix(code, ">") {
			i++
		}
	}
	return out
}

// withoutComments drops each line comment. PowerShell starts one only at the
// start of a word. A quote in a comment is not one in the code after it.
func withoutComments(script string) string {
	var b strings.Builder
	var quote byte
	for i := 0; i < len(script); i++ {
		c := script[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#' && (i == 0 || strings.IndexByte(" \t\r\n;", script[i-1]) >= 0):
			end := strings.IndexByte(script[i:], '\n')
			if end < 0 {
				return b.String()
			}
			i += end
			c = '\n'
		}
		b.WriteByte(c)
	}
	return b.String()
}
