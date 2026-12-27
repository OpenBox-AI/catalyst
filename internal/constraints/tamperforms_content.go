package constraints

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// A shell command's text holds more than commands. Self-protection judges a
// command by what it runs and the paths it names, so it reads each part of
// the text for what it is (splitShellText):
//   - code: the command's own words, and any here-document a shell runs.
//     Every rule reads it.
//   - content: a here-document that a program which runs nothing writes to
//     a file, a commit or the terminal, the words of a read-only program
//     (grep, echo, cat, ls) whose output reaches no program that runs it,
//     and the code of an inline program whose every write the shell model
//     reads (an inline Python program, shellcmd.CallEffect). It is never a
//     target: a report, a commit message or a program's string that
//     mentions the OpenBox home or a guarded command changes nothing; a
//     read program's writes are judged as the command's own. Content
//     written to a file that runs unasked (runsUnasked) is judged as that
//     file (scriptContentViolation).
//   - inline program: a here-document an interpreter runs (python3 -
//     <<EOF) whose writes the shell model cannot read, or one the command
//     writes to a script file and then runs. OpenBox cannot read where such
//     a program writes, so a mention of a guarded command or of the home in
//     it still refuses, and the reason says so (Violation.opaque).
//
// Content is told apart only where the parser read the whole command, and
// a piece of text is set aside only when every place it occurs in the
// command is content: anything else stays code.

// shellParts is a shell command's text split by what each part is.
type shellParts struct {
	// code is the command with its content blanked, the same length, so
	// the parser's offsets still hold.
	code string
	// programs are the texts of inline programs.
	programs []string
	// unread are the inline programs given as an argument (python3 -c CODE)
	// that could not be read. They stay in code, where every rule reads them.
	unread []string
	// scripts are the script files the command writes from content.
	scripts []writtenScript
}

// writtenScript is a script file a command writes, and what it writes.
type writtenScript struct {
	path  string
	lines []string
}

// splitShellText splits script, parsed as p, into its parts. userHome is
// the user's home the parser expanded ~ and $HOME against: a read-only
// word is matched as written. home is the OpenBox home: a word that names
// it is content only in a listing (shellcmd.ListsOnly: names and metadata,
// never a file's contents), and only when every write in the command is one
// the shell model reads and no word recalls another ($_), so the name cannot
// reach a write the command makes somewhere it cannot read. Any other read
// of the home (cat, grep, cp out of it) stays code: the home-folder rule
// refuses it.
func splitShellText(script string, p shellcmd.Parsed, userHome, home string) shellParts {
	parts := shellParts{code: script}
	if p.Unavailable {
		return parts
	}
	// A builtin that changes the shell's state (exec >f, alias, trap, ...)
	// may send later output somewhere no redirect names.
	stateless := !slices.ContainsFunc(p.Calls, func(c shellcmd.Call) bool {
		return stateBuiltins[c.Name] || slices.ContainsFunc(c.Wrappers, func(w string) bool { return stateBuiltins[w] })
	})
	s := contentReader{terminal: stateless, readers: map[*shellcmd.Call][]*shellcmd.Call{}}
	for i := range p.Calls {
		if from := p.Calls[i].PipeFrom; from != nil {
			s.readers[from] = append(s.readers[from], &p.Calls[i])
		}
	}
	mayRun := filesRunBy(p)
	// A listing of the home reads names, never contents. Its words are data
	// wherever its output goes only to the terminal, a file or a program
	// that only reads (sinks), unless a word recalls them for another call
	// ($_), or a program in the command the shell model cannot read may
	// read the home with what the listing showed (a Go or Python program
	// that opens the home's .env after it is listed).
	e := shellcmd.Effect(p)
	listingIsContent := stateless && e.Kind != shellcmd.EffectUnknown && !e.Unreadable() && !shellRecall.MatchString(script)
	var blank []string
	// data sets Argv[k] of call i aside as data. A word naming the home is
	// data only where it is no read of the home (text, below: a listing, a
	// message, a sed script): any other read of the home stays code.
	// A word is set aside once: listing it twice would make it count for more
	// than it is, and a short text (a sed script, p) would then be blanked
	// inside the words that merely contain it (.openbox).
	set := map[[2]int]bool{}
	data := func(i, k int, listing, text bool) {
		if set[[2]int{i, k}] {
			return
		}
		set[[2]int{i, k}] = true
		w := p.Calls[i].Argv[k]
		if !listing && !text && slices.ContainsFunc(homeForms(home), func(h string) bool { return mentionsPath(w, h) }) {
			return
		}
		// The parser expanded a leading ~ or $HOME: the command may spell
		// the word so, and so spelt it may name the home (the text rule
		// reads ~/.openbox as the home wherever OPENBOX_HOME points).
		forms := []string{w}
		if rest, ok := strings.CutPrefix(w, userHome+"/"); ok && userHome != "" {
			spelt := []string{"~/" + rest, "$HOME/" + rest, "${HOME}/" + rest}
			if !listing && !text && slices.ContainsFunc(spelt, homeRef().MatchString) {
				return
			}
			forms = append(forms, spelt...)
		}
		blank = append(blank, forms...)
	}
	safe := func(files []string) bool {
		return !slices.ContainsFunc(files, func(f string) bool { return mayRun(f) || runsUnasked(f) })
	}
	for i := range p.Calls {
		c := &p.Calls[i]
		if c.Heredoc != "" {
			switch {
			case shellcmd.ReadsScriptFromStdin(*c) && !slices.Contains(scriptShells, c.Name):
				if !readProgram(*c, mayRun, home) {
					parts.programs = append(parts.programs, c.Heredoc)
				}
				blank = append(blank, c.Heredoc)
			case shellcmd.ReadsScriptFromStdin(*c):
				// A shell runs it: the parser read it as calls of their own.
			default:
				files, ok := s.contentFiles(c)
				if !ok {
					files, ok = s.messageFiles(c)
				}
				if !ok {
					break
				}
				blank = append(blank, c.Heredoc)
				lines := strings.Split(c.Heredoc, "\n")
				for _, f := range files {
					switch {
					case mayRun(f):
						parts.programs = append(parts.programs, c.Heredoc)
					case runsUnasked(f):
						parts.scripts = append(parts.scripts, writtenScript{path: f, lines: lines})
					}
				}
			}
		}
		// An inline program given as an argument (python3 -c CODE) whose
		// writes the shell model reads: its code is content.
		if code := c.FlagArgs["c"]; len(code) == 1 && shellcmd.IsInterpreter(c.Name) && !slices.Contains(scriptShells, c.Name) {
			if readProgram(*c, mayRun, home) {
				blank = append(blank, code[0])
			} else {
				parts.unread = append(parts.unread, code[0])
			}
		}
		// A message a program files (a commit message, a pull request or
		// issue body) and a sed script that runs nothing are text, wherever
		// the call's other words take it.
		for _, k := range messageWords(*c) {
			data(i, k, false, true)
		}
		if ks, ok := shellcmd.SedScriptWords(*c); ok && c.Literal && len(c.Wrappers) == 0 {
			if files, ok := s.sinks(c); ok && safe(files) && safe(writtenBy(*c)) {
				for _, k := range ks {
					data(i, k, false, true)
				}
			}
		}
		if !dataCall(*c) {
			continue
		}
		files, ok := s.sinks(c)
		if !ok || !safe(files) {
			continue
		}
		listing := listingIsContent && shellcmd.ListsOnly(*c)
		text := textArgs(*c)
		for k := 1; k < len(c.Argv); k++ {
			data(i, k, listing, slices.Contains(text, k))
		}
	}
	parts.code = blankWhereOnly(script, blank)
	return parts
}

// textArgs are the Argv indexes of a read-only call's words that are text,
// not paths it opens: everything echo and printf print, a grep family
// search's patterns (its -e values, or else its first operand), and find's
// name and path patterns. A word misread as a path stays code, which only
// refuses more.
func textArgs(c shellcmd.Call) []int {
	var out []int
	switch c.Name {
	case "echo", "printf":
		for k := 1; k < len(c.Argv); k++ {
			out = append(out, k)
		}
	case "grep", "egrep", "fgrep", "rg", "ag":
		first := 0
		for k := 1; k < len(c.Argv); k++ {
			a := c.Argv[k]
			switch {
			case a == "-e" || a == "--regexp" || a == "-f" || a == "--file":
				if a == "-e" || a == "--regexp" {
					if k+1 < len(c.Argv) {
						out = append(out, k+1)
					}
				}
				first = -1
				k++
			case strings.HasPrefix(a, "--regexp="):
				out = append(out, k)
				first = -1
			case a == "--":
				if first == 0 && k+1 < len(c.Argv) {
					first = k + 1
				}
				k = len(c.Argv)
			case strings.HasPrefix(a, "-"):
			case first == 0:
				first = k
			}
		}
		if first > 0 {
			out = append(out, first)
		}
	case "find":
		for k := 1; k+1 < len(c.Argv); k++ {
			if findPatterns[c.Argv[k]] {
				out = append(out, k+1)
				k++
			}
		}
	}
	return out
}

// findPatterns are find's tests whose value is a name or path pattern.
var findPatterns = map[string]bool{"-name": true, "-iname": true, "-path": true, "-ipath": true, "-wholename": true,
	"-iwholename": true, "-regex": true, "-iregex": true, "-lname": true, "-ilname": true}

// writtenBy are the files a call writes, as the shell model reads them.
func writtenBy(c shellcmd.Call) []string {
	var out []string
	for _, fc := range shellcmd.CallEffect(c).Changes {
		out = append(out, fc.Path)
	}
	return out
}

// messageWords are the Argv indexes of the message a call files and never
// runs: the literal text of git commit and git tag's -m, and of gh's title
// and body (--title, -t, --body, -b), in either spelling of a long option.
// A file-valued flag (-F, --file, --body-file) is not text: the file is read
// and its content goes where the message goes, so its value stays a path
// (see messageFileWords).
func messageWords(c shellcmd.Call) []int {
	if !c.Literal || len(c.Wrappers) > 0 || len(c.Operands) == 0 {
		return nil
	}
	switch {
	case c.Name == "git" && (c.Operands[0] == "commit" || c.Operands[0] == "tag"):
		return c.FlagArgIndexes("message")
	case c.Name == "gh":
		return ghFlagValues(c, ghMessageFlags)
	}
	return nil
}

// messageFileWords are the Argv indexes of the files a call reads its message
// from (git commit -F, --file; gh --body-file, -F). Only `-`, which takes it
// from a here-document, is not a file.
func messageFileWords(c shellcmd.Call) []int {
	if !c.Literal || len(c.Wrappers) > 0 || len(c.Operands) == 0 {
		return nil
	}
	switch {
	case c.Name == "git" && (c.Operands[0] == "commit" || c.Operands[0] == "tag"):
		return c.FlagArgIndexes("file")
	case c.Name == "gh":
		return ghFlagValues(c, ghMessageFileFlags)
	}
	return nil
}

// ghFlagValues are the Argv indexes of the values of gh's flags in set, as
// `--flag value` or `--flag=value`.
func ghFlagValues(c shellcmd.Call, set map[string]bool) []int {
	var out []int
	for k := 1; k < len(c.Argv); k++ {
		name, _, attached := strings.Cut(c.Argv[k], "=")
		if !set[name] {
			continue
		}
		if attached {
			out = append(out, k)
		} else if k+1 < len(c.Argv) {
			out = append(out, k+1)
			k++
		}
	}
	return out
}

// ghMessageFlags are gh's flags whose value is a title or a body it posts;
// ghMessageFileFlags are the ones whose value is a file holding it.
var (
	ghMessageFlags     = map[string]bool{"--title": true, "-t": true, "--body": true, "-b": true}
	ghMessageFileFlags = map[string]bool{"--body-file": true, "-F": true}
)

// messageFiles reports a call whose here-document is the message it files
// (git commit -F -, gh … --body-file -), never run: files are where the
// call's output goes, as for content (contentFiles).
func (s contentReader) messageFiles(c *shellcmd.Call) ([]string, bool) {
	if !slices.ContainsFunc(messageFileWords(*c), func(k int) bool { return c.Argv[k] == "-" }) {
		return nil, false
	}
	return s.sinks(c)
}

// contentReader follows where a call's output goes.
type contentReader struct {
	// terminal is a command with no builtin that changes the shell's
	// state, so the output of a call that is not captured
	// (shellcmd.Call.Captured), neither redirected nor piped, goes to the
	// terminal.
	terminal bool
	// readers are the calls that read each call's output through a pipe.
	readers map[*shellcmd.Call][]*shellcmd.Call
}

// contentFiles reports a call whose here-document is content: a program
// that runs nothing and whose writes the shell model reads (cat, tee, git
// commit -F -), run under no wrapper, whose output reaches no program that
// could run it. files are the files the document may land in: the call's
// own writes and where its output goes.
func (s contentReader) contentFiles(c *shellcmd.Call) ([]string, bool) {
	if len(c.Wrappers) > 0 {
		return nil, false
	}
	e := programEffect(*c)
	if e.Kind == shellcmd.EffectUnknown {
		return nil, false
	}
	files, ok := s.sinks(c)
	if !ok {
		return nil, false
	}
	for _, fc := range e.Changes {
		if fc.Path == "" {
			return nil, false
		}
		files = append(files, fc.Path)
	}
	return files, true
}

// readProgram reports an interpreter call whose inline program's writes
// and reads the shell model places in full, none of them a write to a file
// the command may then run or a read of a file in the OpenBox home: its
// code holds nothing it runs, and its writes are the command's. A program
// that reads the home's files reads their contents, which the home-folder
// rule refuses; one that reads where it computes may be reading them.
func readProgram(c shellcmd.Call, mayRun func(string) bool, home string) bool {
	if !shellcmd.IsInterpreter(c.Name) {
		return false
	}
	e := programEffect(c)
	if e.Kind == shellcmd.EffectUnknown || e.Unreadable() {
		return false
	}
	if slices.ContainsFunc(e.Changes, func(fc check.FileChange) bool { return mayRun(fc.Path) }) {
		return false
	}
	reads, placed := shellcmd.InlineReads(c)
	return placed && !slices.ContainsFunc(reads, func(p string) bool { return underHome(p, home) && !signedRecordPath(p, home) })
}

// underHome reports a path at or inside the OpenBox home, as given or with
// its links resolved.
func underHome(p, home string) bool {
	for _, q := range []string{p, Canonical(p)} {
		for _, h := range homeForms(home) {
			if q != "" && atOrBelow(filepath.ToSlash(filepath.Clean(q)), filepath.ToSlash(h)) {
				return true
			}
		}
	}
	return false
}

// atOrBelow reports the slash-separated path p at or below the directory
// dir, compared as paths are (shellcmd.FoldCase).
func atOrBelow(p, dir string) bool {
	p, dir = shellcmd.FoldCase(p), shellcmd.FoldCase(dir)
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// programEffect is a call's effect without its output redirects: what its
// program does, wherever its output goes.
func programEffect(c shellcmd.Call) shellcmd.EffectResult {
	c.Redirects = slices.DeleteFunc(slices.Clone(c.Redirects), func(r shellcmd.Redirect) bool { return r.Output() })
	return shellcmd.CallEffect(c)
}

// sinks are the files a call's standard output lands in; ok is false when
// it may reach a program that runs it, a descriptor opened elsewhere, a
// file whose name cannot be read, or a substitution, compound or nested
// script that captures it. Every call reading it through a pipe must be a
// dataCall whatever the redirects say (|& carries standard error too).
func (s contentReader) sinks(c *shellcmd.Call) ([]string, bool) {
	file, redirected, ok := stdoutFile(*c)
	if !ok {
		return nil, false
	}
	readers := s.readers[c]
	var files []string
	switch {
	case redirected && file != "":
		files = []string{file}
	case !redirected && len(readers) == 0 && (!s.terminal || c.Captured):
		return nil, false
	}
	for _, r := range readers {
		if !dataCall(*r) {
			return nil, false
		}
		got, ok := s.sinks(r)
		if !ok {
			return nil, false
		}
		files = append(files, got...)
	}
	return files, true
}

// stdoutFile is where a call's own redirects send its standard output: a
// literal file, or (file "") standard error or a device that shows or
// discards it. redirected is false when they leave it alone; ok is false
// when it goes to a descriptor opened elsewhere or to a file whose name
// cannot be read.
func stdoutFile(c shellcmd.Call) (file string, redirected, ok bool) {
	for _, r := range c.Redirects {
		onStdout := r.Fd == "1" || (r.Fd == "" && r.Op != "<>")
		if !onStdout {
			continue
		}
		switch r.Op {
		case ">", ">>", ">|", "&>", "&>>", "<>", ">&":
		default:
			continue
		}
		switch {
		case !r.Literal:
			return "", true, false
		case r.Target == "/dev/stdout", r.Target == "/dev/fd/1", r.Op == ">&" && r.Target == "1":
			// Still standard output.
		case r.Op == ">&" && r.Target == "2", r.Target == "/dev/fd/2",
			!r.Output() && strings.HasPrefix(r.Target, "/dev/") && !strings.HasPrefix(r.Target, "/dev/fd/"):
			file, redirected = "", true // standard error, or a device that shows or discards it
		case r.Op == ">&" && (r.Target == "-" || strings.Trim(r.Target, "0123456789") == ""),
			strings.HasPrefix(r.Target, "/dev/fd/"):
			return "", true, false // a descriptor opened elsewhere
		default:
			file, redirected = r.Target, true
		}
	}
	return file, redirected, true
}

// dataCall reports a call whose words are data: every word literal, run
// under no wrapper, by a program that writes nothing of its own and runs
// nothing (shellcmd.ReadsOnly).
func dataCall(c shellcmd.Call) bool {
	return c.Literal && len(c.Wrappers) == 0 && shellcmd.ReadsOnly(c) && !shellcmd.SedOpensFiles(c)
}

// filesRunBy reports, for a file the command writes, whether the same
// command may then run it: a call runs it as a script (scriptsRun), or a
// call whose effect the shell model cannot read names it in a word or its
// here-document (sh -c "$(cat f)", python3 -c "exec(open('f').read())").
// Files are compared by base name, in the file system's letter case.
func filesRunBy(p shellcmd.Parsed) func(file string) bool {
	ran := map[string]bool{}
	var opaque []string
	for _, c := range p.Calls {
		for _, f := range scriptsRun(c, p.Calls) {
			ran[foldPath(filepath.Base(f))] = true
		}
		if programEffect(c).Kind != shellcmd.EffectUnknown {
			continue
		}
		opaque = append(opaque, foldPath(c.Heredoc))
		for _, w := range c.Argv {
			opaque = append(opaque, foldPath(w))
		}
		for _, r := range c.Redirects {
			opaque = append(opaque, foldPath(r.Target))
		}
	}
	return func(file string) bool {
		base := foldPath(filepath.Base(file))
		return ran[base] || slices.ContainsFunc(opaque, func(w string) bool { return strings.Contains(w, base) })
	}
}

// blankWhereOnly blanks, in script, each text of texts that occurs only
// where texts says it does: as many times as it is listed. A longer text is
// taken first, so a text inside it is counted after it is gone. Blanking
// keeps the length and the line breaks.
//
// Texts are the parser's values, which drop the backslash of an escape
// (and, for a here-document, of any backslash), so the script and the
// texts are compared with every backslash removed.
func blankWhereOnly(script string, texts []string) string {
	want := map[string]int{}
	for _, t := range texts {
		if k := strings.ReplaceAll(t, `\`, ""); strings.TrimSpace(k) != "" {
			want[k]++
		}
	}
	order := make([]string, 0, len(want))
	for k := range want {
		order = append(order, k)
	}
	slices.SortFunc(order, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	// loose is script without its backslashes; at maps each of its bytes
	// back to the script.
	loose := make([]byte, 0, len(script))
	at := make([]int, 0, len(script))
	for i := 0; i < len(script); i++ {
		if script[i] != '\\' {
			loose = append(loose, script[i])
			at = append(at, i)
		}
	}
	out := []byte(script)
	blank := func(b []byte, from, to int) {
		for k := from; k < to; k++ {
			if b[k] != '\n' {
				b[k] = ' '
			}
		}
	}
	for _, k := range order {
		if strings.Count(string(loose), k) != want[k] {
			continue
		}
		from := 0
		for {
			i := strings.Index(string(loose[from:]), k)
			if i < 0 {
				break
			}
			start, end := from+i, from+i+len(k)
			blank(loose, start, end)
			blank(out, at[start], at[end-1]+1)
			from = end
		}
	}
	return string(out)
}

// shellExts are the script types whose lines are commands.
var shellExts = []string{".sh", ".bash", ".zsh", ".ksh", ".fish", ".command", ".ps1"}

// shellFamily reports a script whose lines a shell runs as commands: by
// its #! line when it has one, else by its extension or name (a Makefile's
// recipes), or its place in a git hooks directory. Any other script is
// program source.
func shellFamily(p string, lines []string) bool {
	if len(lines) > 0 && strings.HasPrefix(lines[0], "#!") {
		fields := strings.Fields(strings.TrimPrefix(lines[0], "#!"))
		for len(fields) > 0 && (filepath.Base(fields[0]) == "env" || strings.HasPrefix(fields[0], "-")) {
			fields = fields[1:]
		}
		return len(fields) > 0 && slices.Contains(scriptShells, filepath.Base(fields[0]))
	}
	base := filepath.Base(p)
	switch {
	case slices.Contains(shellExts, strings.ToLower(filepath.Ext(base))):
		return true
	case slices.Contains(scriptNames, base) && !strings.HasSuffix(base, ".json"):
		return true
	}
	return strings.Contains(filepath.ToSlash(p), "/.git/hooks/")
}

// scriptContentViolation judges what a change writes into the script file
// p, by what the script runs when it is run: a shell script's lines as a
// command (selfAckScript), program source by the commands it holds
// (sourceSelfAck).
func scriptContentViolation(p string, lines []string, home string) Violation {
	if shellFamily(p, lines) {
		return selfAckScript(strings.Join(lines, "\n"), "", home)
	}
	if strings.HasSuffix(filepath.ToSlash(p), "/.git/config") {
		// A git alias or helper whose value starts with ! is a shell
		// command git runs.
		var cmds []string
		for _, l := range lines {
			if _, v, ok := strings.Cut(l, "="); ok {
				if v = strings.TrimSpace(v); strings.HasPrefix(v, "!") {
					cmds = append(cmds, strings.TrimPrefix(v, "!"))
				}
			}
		}
		if v := selfAckScript(strings.Join(cmds, "\n"), "", home); v.hit() {
			return v
		}
	}
	return sourceSelfAck(strings.Join(lines, "\n"), home)
}

// openboxCommandWord is openbox followed by a word, where a command line
// in program source may start.
var openboxCommandWord = regexp.MustCompile(`(?i)\bopenbox(?:\.exe)?[ \t]+[A-Za-z-]`)

// sourceSelfAck reports program source that would run a guarded openbox
// command: as an argument list, behind a decoded payload or quotes that
// split its name, or as a command line held in a string. Its other text
// (comments, messages, documentation) names nothing it runs. The home is
// matched only as an absolute path, the one form of it every language
// reads as written: ~ and $HOME are expanded by a shell, not by a string.
func sourceSelfAck(body, home string) Violation {
	if v := listFormSelfAck(body); v.hit() {
		return v
	}
	if v := decodedSelfAck(body); v.hit() {
		return v
	}
	if unquoted := quoteChars.Replace(body); openboxCount(unquoted) > openboxCount(body) {
		if v := guardedText(unquoted); v.hit() {
			return v
		}
	}
	for _, m := range openboxCommandWord.FindAllStringIndex(body, -1) {
		if v := commandLineSelfAck(commandLineAt(body, m[0]), home); v.hit() {
			return v
		}
	}
	switch {
	case selfAckModeAssign.MatchString(body):
		return violation(ruleMode, whyModeAssign)
	case selfAckLaunchd.MatchString(body):
		return violation(ruleLaunchd, "the command stops an OpenBox launchd job")
	case selfAckEndpoint.MatchString(body):
		return violation(ruleAckEndpoints, "the command calls OpenBox's acknowledgement endpoints")
	}
	unsigned := withoutSignedRecordMentions(body, home)
	for _, h := range homeForms(home) {
		if mentionsPath(unsigned, h) {
			return violation(ruleHomeFolder, whyHomeFolder)
		}
	}
	return Violation{}
}

func openboxCount(text string) int { return strings.Count(strings.ToLower(text), "openbox") }

// commandLineAt is the command line program source may hold around the
// openbox at offset at: from the nearest quote, separator or line start
// before it, to the same quote's close or the end of the line.
func commandLineAt(text string, at int) string {
	start := strings.LastIndexAny(text[:at], "'\"`(;&|\n") + 1
	end := len(text)
	if start > 0 && strings.ContainsRune("'\"`", rune(text[start-1])) {
		if i := strings.IndexByte(text[at:], text[start-1]); i >= 0 {
			end = at + i
		}
	}
	if i := strings.IndexByte(text[at:end], '\n'); i >= 0 {
		end = at + i
	}
	return text[start:end]
}

// commandLineSelfAck judges one command line read from program source as
// the shell would run it; one the parser cannot read is judged by its
// text.
func commandLineSelfAck(line, home string) Violation {
	p := shellcmd.Parse(line, "", "")
	if v := parsedSelfAck(p, throwaway{}, home); v.hit() || !p.Unavailable {
		return v
	}
	return guardedText(line)
}

// programSelfAck judges the code of a program the command runs (an inline
// program, a script that is not a shell's): first as source
// (sourceSelfAck), where a match is a command the program runs or the
// home's path it names (seen); then, since OpenBox cannot read where the
// program writes, by every text rule over its whole text (not seen: the
// refusal says OpenBox could not tell, Violation.opaque).
func programSelfAck(text, home string) (v Violation, seen bool) {
	if v := sourceSelfAck(text, home); v.hit() {
		return v, true
	}
	if v := evasiveSelfAck(text, text, shellcmd.Parsed{}, throwaway{}); v.hit() {
		return v, false
	}
	return textSelfAck(text, text, home), false
}
