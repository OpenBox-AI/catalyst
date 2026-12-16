package shellcmd

import (
	"path"
	"strings"
)

// zsh replaces a word that starts with an unquoted =name by the path of the
// command name on PATH (or in its command table). Such a word starts in more
// places than a reader of the command can list: after a blank or an
// operator, after an assignment's = or a : in its value (x=a:=name), in an
// unquoted ${...} default, pattern replacement or :s modifier (whose
// delimiter may be a letter), in a brace expansion, and after any expansion
// that comes out empty ($u=name, $x:e=name, $~u=name). ZshEqualsReader reads
// a command's text for every = that may start one, as zsh reads the text:
// only an unquoted = counts, since zsh never expands a quoted one, and
// quoted text counts where a shell reads it again as code (eval, trap, zsh
// -c, source <(...), a script piped or fed as a here-document to a shell, a
// function or alias the text defines, a glob qualifier's code), read as the
// nested script it is.

// ZshEqualsRef is the text after an = that may start a zsh =name word. Name
// is the name zsh would read, quotes and backslashes removed and folded as
// paths are (FoldsCase, ASCII), up to a blank, an operator, an expansion or
// a brace, and at most the reader's MaxName bytes; Open is set when an
// expansion or a brace expansion follows, so the name may go on with any
// text. Name is only valid during the Visit call.
type ZshEqualsRef struct {
	Name []byte
	Open bool
}

// ZshEqualsReader reads a command's text for the places zsh's =name
// expansion may start a word (ZshEqualsRef).
type ZshEqualsReader struct {
	// MaxName bounds a ref's Name; Visit may change it as it goes.
	MaxName int
	// Visit is given each ref as it is read, and returns true to stop.
	Visit func(ZshEqualsRef) bool
	// PathFolder, when set, is given each folder an assignment to PATH or
	// path adds that the read can place (zshPathText): a folder written out,
	// in Home when written $HOME/... or ~/..., in Cwd when relative. It
	// returns false when it takes no more. A change whose folders cannot be
	// read, or that it refused, sets PathEdit; unset, every change does.
	PathFolder func(dir string) bool
	// Home and Cwd place those folders; empty leaves the folders they
	// would place unread.
	Home, Cwd string
}

// ZshEqualsFacts is what a read found besides its refs.
type ZshEqualsFacts struct {
	// PathEdit: the text may change PATH or zsh's path to folders the read
	// cannot name (an assignment whose value holds another expansion, set
	// -A, read, printf -v, a for loop, ${PATH::=...}, any of these to a name
	// that cannot be read, or, without PathFolder, any change), and so where
	// =name looks.
	PathEdit bool
	// TableEdit: the text may change zsh's command table (hash name=...,
	// though not hash -d, which names a directory; an assignment to
	// commands[...] or commands, set -A commands), and so the program =name
	// stands for wherever PATH leads.
	TableEdit bool
	// RuntimeTableEdit: a command whose name is only known when it runs is
	// given a name=value word ($h zz=/x/openbox): it may be hash.
	RuntimeTableEdit bool
	// Refs: the text holds a ref.
	Refs bool
	// Stopped: Visit stopped the read.
	Stopped bool
}

// Read reads script, run by zsh when zsh is set and otherwise by a shell
// that keeps =name as written (where only a zsh it runs, as in bash -c 'zsh
// -c ...', counts), and gives Visit each ref in turn. A text nested past
// what the read follows (zshMaxDepth levels, or nested reading of more than
// zshWorkFactor times the text) is read flat: every = that may start a
// word, quoted or not, is a ref, and the text counts as changing PATH.
// Quoted text that zsh may expand or run after all is read flat too, with
// no PATH change for it: a value ${~x}, $~x or the GLOB_SUBST option
// expands as if unquoted, and a file the text writes and then runs in zsh
// (source f, zsh f, zsh < f) runs what it wrote. GLOB_SUBST counts where
// the text turns it on (setopt, set -o, zsh -o, options[...]) or names both
// the options table and the option (optionsGlobSubst), not where it only
// names the option (grep GLOB_SUBST, setopt no_glob_subst).
func (r *ZshEqualsReader) Read(script string, zsh bool) ZshEqualsFacts {
	z := &zshReading{r: r, budget: zshWorkFactor*len(script) + zshWorkSlack}
	// With AUTO_CD a folder's name alone changes the working folder.
	z.cwdEdit = zshOption(script, "autocd")
	z.text(script, zsh, rereadNone, 0)
	if !z.done() && (len(z.defined) > 0 || z.allFuncs) {
		// A function or alias the text defines may be called before its
		// definition is read (from another function, in a loop): read the
		// text again knowing every name.
		z.funcs, z.defined = z.defined, nil
		z.text(script, zsh, rereadNone, 0)
	}
	if z.homeUsed && z.homeEdit || z.cwdUsed && z.cwdEdit {
		// A folder placed in $HOME or the working folder, which the text may
		// change first.
		z.facts.PathEdit = true
	}
	switch {
	case z.facts.Stopped:
	case z.flat:
		z.facts.PathEdit = true
		z.flatRefs(script)
	case strings.Contains(script, "$~") || strings.Contains(script, "${~") || z.globSubst || optionsGlobSubst(script) || shebangGlobSubst(script) || z.writtenRuns():
		z.flatRefs(script)
	}
	return z.facts
}

const (
	// zshMaxDepth bounds how deep substitutions, expansions and nested
	// texts are read.
	zshMaxDepth = 48
	// zshWorkFactor and zshWorkSlack bound the bytes the texts read again
	// (nested scripts, re-read pipelines) may add to a read.
	zshWorkFactor = 8
	zshWorkSlack  = 1 << 20
	// zshMaxFuncs bounds the function and alias names a read keeps; past
	// it every command may be one.
	zshMaxFuncs = 256
)

type zshReading struct {
	r     *ZshEqualsReader
	facts ZshEqualsFacts
	// funcs are the functions and aliases an earlier pass found, defined
	// those this pass finds; allFuncs is set past zshMaxFuncs.
	funcs, defined map[string]bool
	allFuncs       bool
	work, budget   int
	// flat is set when the depth or the budget ran out: the read stops, and
	// Read reads the whole text flat.
	flat bool
	buf  []byte
	// homeUsed and cwdUsed: a PATH folder was placed in $HOME or the working
	// folder; homeEdit and cwdEdit: the text may change HOME or the working
	// folder (cd, a command whose name is only known when it runs).
	homeUsed, cwdUsed, homeEdit, cwdEdit bool
	// written are the names of the files the text writes (a redirect, tee),
	// ran those it runs in zsh (source, ., zsh f, zsh < f); writtenAny and
	// ranAny stand for a name that cannot be read or past zshMaxFiles.
	written, ran       map[string]bool
	writtenAny, ranAny bool
	// vars are the literal values the text gives names (h=hash).
	vars map[string]string
	// pathValues are the PATH values already read (up to zshMaxVars): the
	// same value read again places the same folders.
	pathValues map[pathValueKey]bool
	// pathFull: PathFolder took no more folders, so none adds anything.
	pathFull bool
	// globSubst: the text may turn on the GLOB_SUBST option.
	globSubst bool
}

// optionsGlobSubst reports text that names both zsh's options table (the
// word options, in any case, not the end of a longer name such as
// local_options) and the GLOB_SUBST option, in any spelling: any builtin
// that sets a name may turn the option on through the table
// (${options[globsubst]::=on}, printf -v 'options[globsubst]' on, set -A
// options globsubst on, read -A options), more forms than the read lists.
func optionsGlobSubst(script string) bool {
	if !zshOption(script, "globsubst") {
		return false
	}
	lower := strings.ToLower(script)
	for i := strings.Index(lower, "options"); i >= 0; {
		if i == 0 || !nameByte(lower[i-1]) {
			return true
		}
		next := strings.Index(lower[i+1:], "options")
		if next < 0 {
			break
		}
		i += 1 + next
	}
	return false
}

// shebangGlobSubst reports a #! line that may turn on GLOB_SUBST
// (#!/bin/zsh -o globsubst).
func shebangGlobSubst(script string) bool {
	if !strings.HasPrefix(script, "#!") {
		return false
	}
	line, _, _ := strings.Cut(script, "\n")
	return zshOption(line, "globsubst")
}

func (z *zshReading) done() bool { return z.facts.Stopped || z.flat }

// zshMaxFiles bounds the file names a read keeps for writtenRuns;
// zshMaxVars and zshMaxVarValue the literal values it keeps for names.
const (
	zshMaxFiles    = 256
	zshMaxVars     = 256
	zshMaxVarValue = 256
)

// setVar records the literal value the text gives name, which a command
// word $name runs.
func (z *zshReading) setVar(name, value string) {
	if z.vars == nil {
		z.vars = map[string]string{}
	}
	if _, ok := z.vars[name]; ok || len(z.vars) < zshMaxVars {
		z.vars[name] = value
	}
}

// wrote records a file the text writes, by its name.
func (z *zshReading) wrote(name string, literal bool) {
	z.writtenAny = zshRecord(&z.written, name, literal) || z.writtenAny
}

// runs records a file the text runs in zsh, by its name.
func (z *zshReading) runs(name string, literal bool) {
	z.ranAny = zshRecord(&z.ran, name, literal) || z.ranAny
}

// zshRecord adds name's last element to set, and reports one it cannot
// keep: not literal, or past zshMaxFiles.
func zshRecord(set *map[string]bool, name string, literal bool) bool {
	if !literal || len(*set) >= zshMaxFiles {
		return true
	}
	if *set == nil {
		*set = map[string]bool{}
	}
	(*set)[path.Base(name)] = true
	return false
}

// writtenRuns reports a file the text may both write and run in zsh.
func (z *zshReading) writtenRuns() bool {
	switch {
	case len(z.ran) == 0 && !z.ranAny:
		return false
	case z.writtenAny || z.ranAny && len(z.written) > 0:
		return true
	}
	for name := range z.ran {
		if z.written[name] {
			return true
		}
	}
	return false
}

// zshReread is how quoted text is read again: not at all, as code zsh
// runs, or as code another shell runs (where only a zsh it runs counts).
type zshReread uint8

const (
	rereadNone zshReread = iota
	rereadZsh
	rereadOther
)

// text reads s as a script of its own: the command, a nested script, a
// pipeline read again.
func (z *zshReading) text(s string, zsh bool, reread zshReread, depth int) {
	if z.done() {
		return
	}
	if depth > zshMaxDepth {
		z.flat = true
		return
	}
	if depth > 0 {
		z.work += len(s)
		if z.work > z.budget {
			z.flat = true
			return
		}
	}
	l := &zshLexer{z: z, s: s, zsh: zsh, reread: reread, depth: depth}
	if depth != 0 && len(s) <= zshMaxVarValue && l.simpleScript() {
		return
	}
	l.code(0)
}

// simpleScript handles a nested script consisting solely of a plain assignment
// or parameter. Neither contains an equals expansion, quoting or a pipeline.
// Use the regular semantic handlers, including changes to PATH and variables.
func (l *zshLexer) simpleScript() bool {
	word := strings.Trim(l.s, " \t\r")
	if word == "" {
		return true
	}
	if word[0] == '$' {
		if len(word) == 1 || !onlyNameBytes(word[1:]) {
			return false
		}
		// The expanded word is the command itself. Its actual value can
		// depend on assignments already seen in this pass.
		start := strings.Index(l.s, word)
		l.i = start + len(word)
		var cmd zshCmd
		l.word(&zshWord{start: start, expand: true}, &cmd, &zshPipe{})
		l.endCommand(&cmd)
		return true
	}
	// afterName conservatively treats a name of maxNameRun bytes as
	// unknown. Keep those assignments on the full reader path.
	name, value, ok := strings.Cut(word, "=")
	if !ok || name == "" || len(name) >= maxNameRun || name[0] >= '0' && name[0] <= '9' || !onlyNameBytes(name) || !onlyNameBytes(value) {
		return false
	}
	l.i = len(l.s)
	l.assignWord(word, name, &zshCmd{})
	return true
}

func onlyNameBytes(s string) bool {
	for i := 0; i < len(s); i++ {
		if !nameByte(s[i]) {
			return false
		}
	}
	return true
}

// nested reads text as the script a shell runs, in the mode mode.
func (l *zshLexer) nested(text string, mode zshReread) {
	if mode != rereadNone {
		l.z.text(text, mode == rereadZsh, rereadNone, l.depth+1)
	}
}

// Reader kinds: a command that runs quoted text as code. zsh runs it as
// zsh; same runs it in the shell the command is in (eval, trap, source, an
// alias or function the text defines); other runs it in a shell that keeps
// =name as written.
const (
	readerZsh uint8 = 1 << iota
	readerSame
	readerOther
)

// zshAnyWordReaders run their arguments, or a string among them, as code,
// wherever they stand in a command (after sudo, xargs, find -exec, timeout
// and the like). script, su, tmux, screen, parallel and entr run it in
// $SHELL, which may be zsh; env -S splits a string into a command.
var zshAnyWordReaders = map[string]uint8{
	"zsh": readerZsh, "script": readerZsh, "su": readerZsh, "tmux": readerZsh, "screen": readerZsh,
	"parallel": readerZsh, "entr": readerZsh,
	"sh": readerOther, "bash": readerOther, "dash": readerOther, "ksh": readerOther, "mksh": readerOther,
	"fish": readerOther, "csh": readerOther, "tcsh": readerOther, "busybox": readerOther, "env": readerOther,
	"watch": readerOther,
}

// zshCommandReaders run their arguments as code in the shell they are in,
// when they are the command.
var zshCommandReaders = map[string]bool{"eval": true, "trap": true, "source": true, ".": true, "alias": true, "sched": true}

// zshPrecommands leave the next word in command position.
var zshPrecommands = map[string]bool{
	"{": true, "}": true, "!": true, "if": true, "then": true, "else": true, "elif": true, "fi": true, "do": true, "done": true,
	"while": true, "until": true, "esac": true, "time": true, "command": true, "builtin": true, "noglob": true,
	"nocorrect": true, "exec": true, "-": true, "coproc": true,
}

// Builtins that set the variables their arguments name.
var (
	zshDeclarers = map[string]bool{"export": true, "typeset": true, "declare": true, "local": true, "readonly": true,
		"integer": true, "float": true, "private": true}
	zshNameReaders = map[string]bool{"read": true, "vared": true, "getopts": true, "sysread": true, "zparseopts": true,
		"mapfile": true, "readarray": true, "getln": true}
	// zshNameOptions set the name given after one of the option letters
	// (zformat -f name, strftime -s name, zstat -A name).
	zshNameOptions = map[string]string{"zformat": "fa", "strftime": "s", "zstat": "AH", "zselect": "aA", "pcre_match": "av"}
)

// readValueOptions are read's options whose value may be the next word
// (read -t 5, read -u $fd, read -d :); the value is no name.
const readValueOptions = "tkudp"

type zshLexer struct {
	z      *zshReading
	s      string
	i      int
	zsh    bool
	reread zshReread
	depth  int
	// rec is how deep expansions nest (${${...}}, "$("...")").
	rec    int
	delims [256]bool // the delimiters of the :s modifiers seen so far
	// parens and cases are the subshells and case statements open in this
	// code: a ) in them does not end it.
	parens, cases int
	// unhandled is set when quoted text that matters read again was not:
	// a command around this code may still read it again.
	unhandled bool
	// cond is set inside [[ ... ]], where =~ is the regex operator.
	cond bool
}

// zshWord is a word being read.
type zshWord struct {
	on    bool
	start int
	lit   [40]byte
	n     int
	long  bool // longer than lit holds
	// expand: the word holds an expansion, so it has no literal value.
	expand bool
	// quoted: a quoted part of it, or of code inside it, holds text that
	// matters if a shell reads it again (zshMatters) and was not read so.
	quoted bool
}

func (w *zshWord) add(c byte) {
	if w.n < len(w.lit) {
		w.lit[w.n] = c
		w.n++
	} else {
		w.long = true
	}
}

// literal is the word's value, when it holds no expansion.
func (w *zshWord) literal(raw string) (string, bool) {
	if w.expand || w.long {
		return "", false
	}
	if len(raw) == w.n+2 && (raw[0] == '\'' || raw[0] == '"') && raw[len(raw)-1] == raw[0] {
		// The comparison below still checks the lexer's actual value.
		raw = raw[1 : len(raw)-1]
	}
	if raw == string(w.lit[:w.n]) {
		return raw, true
	}
	return string(w.lit[:w.n]), true
}

// zshMatters reports quoted text that may matter read again as code: an =
// that may start a word, an expansion that may become one or name a
// variable, a name that may change PATH or the command table, or the
// GLOB_SUBST option a builtin may turn on.
func zshMatters(text string) bool {
	return strings.ContainsAny(text, "=$`") || strings.Contains(text, "PATH") || strings.Contains(text, "path") ||
		strings.Contains(text, "commands") || zshOption(text, "globsubst")
}

// zshCmd is the simple command being read.
type zshCmd struct {
	seen   bool   // the command word was read
	name   string // the command word, when literal
	args   int    // words read after it
	prev   string // the word before, when literal
	reader uint8
	redir  bool // the next word is a redirect's target
	here   bool // the next word is a here-string: the command's input
	array  bool // inside an assignment's (...)
	forIn  bool // a for loop's in, or its list, was read
	env    bool // env runs the command: its NAME=value words are assignments
	// runtime: the command word is an expansion, so the program is only
	// known when it runs.
	runtime bool
	// arrayOf is what the elements of the array being assigned are.
	arrayOf zshArray
	// hashDirs: hash was given -d, so its name=dir words name directories.
	hashDirs bool
	// eval: the command is run by eval, so its words make a command of
	// their own. argStart and argEnd bound the words after eval.
	eval             bool
	argStart, argEnd int
	// redirOut and redirIn: the redirect being read writes, or is the
	// command's standard input (input, when literal).
	redirOut, redirIn bool
	input             string
	// prefix are the PATH, path and HOME assignments before the command
	// word (PATH=... cmd): they change where =name looks only for code the
	// command runs, not for the command's own words or later commands.
	prefix []string
}

// zshMaxPrefix bounds the assignments a command keeps for later; past it
// they apply at once.
const zshMaxPrefix = 16

// zshArray is what an array assignment's elements are to the read.
type zshArray uint8

const (
	arrayData zshArray = iota
	arrayPath          // folders of path
	arrayCode          // keys and code of functions or aliases
)

// zshPipe is the pipeline being read: a reader in any of its commands may
// read the output of the others.
type zshPipe struct {
	start   int
	reader  uint8
	pending bool // quoted text that matters was not read again
}

// zshDoc is a here-document whose body follows the line.
type zshDoc struct {
	delim  string
	quoted bool
	strip  bool // <<-: leading tabs are removed
	pipe   *zshPipe
}

// mode is how a command with the reader kinds kinds reads its quoted text.
func (l *zshLexer) mode(kinds uint8) zshReread {
	switch {
	case kinds&readerZsh != 0, kinds&readerSame != 0 && l.zsh, kinds != 0 && l.reread == rereadZsh:
		return rereadZsh
	case kinds != 0:
		return rereadOther
	}
	return l.reread
}

// code reads code up to the byte close (0 for the end of the text), which
// it steps over: a script, or a command or process substitution's code.
func (l *zshLexer) code(close byte) {
	var cmd zshCmd
	var w zshWord
	pipe := &zshPipe{start: l.i}
	var docs []zshDoc
	s := l.s
	begin := func() {
		if !w.on {
			w.on, w.start = true, min(l.i, len(s))
		}
	}
	endWord := func() {
		if w.on {
			l.word(&w, &cmd, pipe)
			w = zshWord{}
		}
	}
	endCmd := func() {
		endWord()
		l.endCommand(&cmd)
		pipe.reader |= cmd.reader
		cmd = zshCmd{}
	}
	endPipe := func() {
		endCmd()
		switch {
		case pipe.pending && pipe.reader != 0 && l.reread == rereadNone:
			// A reader later in the pipeline reads what came before it: read
			// the pipeline again, its quoted text as code.
			l.z.text(s[min(pipe.start, len(s)):min(l.i, len(s))], l.zsh, l.mode(pipe.reader), l.depth+1)
		case pipe.pending:
			l.unhandled = true
		}
		if len(docs) != 0 {
			// A pending heredoc still points at the pipeline it came from.
			pipe = &zshPipe{start: l.i}
		} else {
			*pipe = zshPipe{start: l.i}
		}
	}
	for l.i < len(s) && !l.z.done() {
		c := s[l.i]
		if close == '`' && c == '`' {
			endPipe()
			l.i++
			return
		}
		switch c {
		case ' ', '\t', '\r':
			endWord()
			l.i++
		case '\n':
			endCmd()
			l.i++
			if len(docs) > 0 {
				l.docs(docs)
				docs = docs[:0]
			}
			endPipe()
		case ';':
			endPipe()
			l.i++
			if l.i < len(s) && strings.IndexByte(";&|", s[l.i]) >= 0 {
				l.i++
			}
			pipe.start = l.i
		case '&':
			if l.i+1 < len(s) && s[l.i+1] == '>' { // &> and &>>
				endWord()
				l.i += 2
				if l.i < len(s) && s[l.i] == '>' {
					l.i++
				}
				cmd.redir, cmd.redirOut = true, true
				continue
			}
			endPipe()
			l.i++
			if l.i < len(s) && strings.IndexByte("&|!", s[l.i]) >= 0 {
				l.i++
			}
			pipe.start = l.i
		case '|':
			if l.i+1 < len(s) && s[l.i+1] == '|' {
				endPipe()
				l.i += 2
				pipe.start = l.i
				continue
			}
			endCmd()
			l.i++
			if l.i < len(s) && s[l.i] == '&' {
				l.i++
			}
		case '<', '>':
			l.redirect(c, &w, &cmd, pipe, &docs, begin, endWord)
		case '(':
			l.paren(&w, &cmd, begin, endWord, endCmd)
		case ')':
			endWord()
			switch {
			case cmd.array:
				cmd.array, cmd.arrayOf = false, arrayData
				l.i++
			case l.parens > 0:
				l.parens--
				endCmd()
				l.i++
			case l.cases > 0:
				endCmd() // a case pattern's end
				l.i++
			case close == ')':
				endPipe()
				l.i++
				return
			default:
				endCmd()
				l.i++
			}
		case '`':
			begin()
			w.expand = true
			l.i++
			w.quoted = l.sub('`', l.mode(cmd.reader)) || w.quoted
		case '#':
			if w.on {
				w.add(c)
				l.i++
				continue
			}
			for l.i < len(s) && s[l.i] != '\n' { // a comment
				l.i++
			}
		case '\\':
			if l.i+1 < len(s) && s[l.i+1] == '\n' {
				l.i += 2 // a line continuation
				continue
			}
			begin()
			if l.i+1 < len(s) {
				w.add(s[l.i+1])
				w.quoted = w.quoted || zshMatters(s[l.i+1:l.i+2])
			}
			l.i += 2
		case '\'':
			begin()
			l.single(&w)
		case '"':
			begin()
			l.i++
			l.dq(&w, l.mode(cmd.reader), '"')
		case '$':
			begin()
			l.dollar(&w, l.mode(cmd.reader), false)
		case '=':
			begin()
			if l.i+1 < len(s) && s[l.i+1] == '(' && w.start == l.i { // =(...)
				w.expand = true
				l.i += 2
				w.quoted = l.sub(')', l.mode(cmd.reader)) || w.quoted
				continue
			}
			if l.zsh && !(l.cond && w.start == l.i && regexOperator(s, l.i)) {
				l.ref(l.i)
			}
			w.add(c)
			l.i++
		case ':':
			begin()
			if modifierColon(s, l.i) {
				l.colon(l.i)
			}
			w.add(c)
			l.i++
		default:
			begin()
			w.add(c)
			l.i++
		}
	}
	l.i = min(l.i, len(s)) // past an unclosed quote or a trailing backslash
	if len(docs) > 0 && !l.z.done() {
		l.docs(docs)
	}
	endPipe()
}

// redirect reads a redirect operator at l.i, or a <(...) or >(...)
// process substitution.
func (l *zshLexer) redirect(c byte, w *zshWord, cmd *zshCmd, pipe *zshPipe, docs *[]zshDoc, begin, endWord func()) {
	s := l.s
	if l.i+1 < len(s) && s[l.i+1] == '(' {
		begin()
		w.expand = true
		l.i += 2
		w.quoted = l.sub(')', l.mode(cmd.reader)) || w.quoted
		return
	}
	endWord()
	switch {
	case strings.HasPrefix(s[l.i:], "<<<"):
		l.i += 3
		cmd.redir, cmd.here = true, true
	case strings.HasPrefix(s[l.i:], "<<"):
		l.i += 2
		strip := l.i < len(s) && s[l.i] == '-'
		if strip {
			l.i++
		}
		d := l.docDelim()
		d.strip, d.pipe = strip, pipe
		*docs = append(*docs, d)
	default:
		from := l.i
		l.i++
		for l.i < len(s) && strings.IndexByte("<>&|!", s[l.i]) >= 0 {
			l.i++
		}
		op := s[from:l.i]
		cmd.redir = true
		// >&2 and <&0 copy a descriptor; <> opens for writing too.
		cmd.redirOut = strings.Contains(op, ">") && !strings.HasSuffix(op, "&")
		cmd.redirIn = op == "<"
	}
}

// paren reads a ( in code: a function's (), an array assignment's list, a
// glob qualifier or pattern group in a word, an arithmetic command, or a
// subshell.
func (l *zshLexer) paren(w *zshWord, cmd *zshCmd, begin, endWord, endCmd func()) {
	s := l.s
	closes := func() (int, bool) { // the ) of a () that follows
		j := l.i + 1
		for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
			j++
		}
		return j, j < len(s) && s[j] == ')'
	}
	if w.on {
		raw := s[w.start:min(l.i, len(s))]
		if name, ok := w.literal(raw); ok && name != "" && !strings.ContainsAny(raw, `'"\`) && (!cmd.seen || cmd.name == "function") {
			if j, ok := closes(); ok { // name() { ... }
				l.define(name)
				*w, *cmd = zshWord{}, zshCmd{}
				l.i = j + 1
				return
			}
		}
		if strings.HasSuffix(raw, "=") {
			// An array assignment: its elements are words of their own.
			endWord()
			cmd.array = true
			l.i++
			return
		}
		// A glob qualifier or pattern group: its quoted text may be code
		// (*(e:'...':), *(+name)).
		l.i++
		w.expand = true
		l.group(w)
		return
	}
	if cmd.seen && cmd.args == 0 && cmd.name != "" {
		if j, ok := closes(); ok { // name () { ... }
			l.define(cmd.name)
			*cmd = zshCmd{}
			l.i = j + 1
			return
		}
	}
	if !cmd.seen && l.i+1 < len(s) && s[l.i+1] == '(' { // (( arithmetic ))
		l.i += 2
		l.arith('(', 2)
		begin()
		w.expand = true
		return
	}
	endCmd()
	l.parens++
	l.i++
}

// define records a function or alias name the text defines.
func (l *zshLexer) define(name string) {
	z := l.z
	if z.defined == nil {
		z.defined = map[string]bool{}
	}
	if len(z.defined) >= zshMaxFuncs {
		z.allFuncs = true
		return
	}
	z.defined[name] = true
}

// word ends the word w of the command cmd.
func (l *zshLexer) word(w *zshWord, cmd *zshCmd, pipe *zshPipe) {
	raw := l.s[w.start:min(l.i, len(l.s))]
	lit, isLit := w.literal(raw)
	assign := false
	switch {
	case cmd.redir && !cmd.here:
		l.redirectTarget(cmd, lit, isLit)
		return // a file the command reads or writes
	case cmd.redir:
		cmd.redir, cmd.here = false, false
	case cmd.array:
		l.element(cmd, raw)
	case !cmd.seen:
		if name, ok := assignmentName(raw); ok {
			if cmd.eval && strings.ContainsAny(raw, `\'"`) {
				// eval path=\(...\): what eval assigns is read with its words
				// joined, when the command ends.
				assign = true
				break
			}
			if l.prefixAssign(raw, name, cmd) {
				assign = true
				break
			}
			l.assignWord(raw, name, cmd)
			assign = true
			break
		}
		if isLit && zshPrecommands[lit] {
			if lit == "esac" && l.cases > 0 {
				l.cases--
			}
			break
		}
		cmd.seen, cmd.name, cmd.runtime = true, lit, !isLit
		if !isLit {
			// $h after h=hash: the program the text gave the name, as well
			// as any it may hold when it runs.
			if v, ok := l.z.vars[zshParamName(raw)]; ok {
				cmd.name, lit, isLit = v, v, true
			}
		}
		if isLit && lit == "eval" {
			// eval runs its words as a command: they are read in place as
			// one (eval hash zz=...), and their quoted text again, joined,
			// when the command ends.
			cmd.seen, cmd.name, cmd.runtime, cmd.eval = false, "", false, true
			cmd.reader |= readerSame
			cmd.argStart = min(l.i, len(l.s))
			break
		}
		if cmd.runtime || zshDirChangers[lit] {
			l.z.cwdEdit = true
		}
		if isLit && (zshCommandReaders[lit] || l.z.funcs[lit] || l.z.defined[lit] || l.z.allFuncs) {
			cmd.reader |= readerSame
		}
		switch lit {
		case "case":
			l.cases++
		case "[[":
			l.cond = true
		}
	default:
		cmd.args++
		l.argument(cmd, raw, lit, isLit)
	}
	if cmd.eval {
		cmd.argEnd = min(l.i, len(l.s))
	}
	if isLit && lit == "]]" {
		l.cond = false
	}
	switch {
	case assign:
	case isLit:
		base := path.Base(lit)
		if k, ok := zshAnyWordReaders[base]; ok {
			cmd.reader |= k
			cmd.env = cmd.env || base == "env"
		} else if zshExecutable(base) {
			cmd.reader |= readerZsh // zsh-5.9
		}
	case zshShellWord(raw):
		// $SHELL is the user's shell: zsh on macOS.
		cmd.reader |= readerZsh
	}
	switch {
	case !w.quoted:
	case cmd.eval:
		// eval's words are read together when the command ends.
	default:
		if mode := l.mode(cmd.reader); mode != rereadNone {
			l.nested(zshDequote(raw), mode)
		} else {
			pipe.pending = true
		}
	}
	cmd.prev = lit
}

// endCommand ends the simple command cmd: its prefix assignments count
// where it runs code (prefixAssign), eval runs its words, quoted or not,
// joined as one script (eval hash zz=..., eval commands\[zz\]=...), and a
// file fed to zsh on its standard input is one the text runs.
func (l *zshLexer) endCommand(cmd *zshCmd) {
	if len(cmd.prefix) > 0 && (!cmd.seen || cmd.eval || cmd.runtime || cmd.reader != 0) {
		// A plain assignment, or one given to eval, a function, a shell or a
		// program named at run time, which may run code that reads it.
		for _, raw := range cmd.prefix {
			name, _ := assignmentName(raw)
			l.assignWord(raw, name, cmd)
		}
	}
	if cmd.input != "" && (cmd.reader&readerZsh != 0 || cmd.name == "source" || cmd.name == ".") {
		l.z.runs(cmd.input, true)
	}
	if !cmd.eval || cmd.argEnd <= cmd.argStart {
		return
	}
	// Words with no quoting were read in place as the command eval runs.
	if words := l.s[cmd.argStart:cmd.argEnd]; strings.ContainsAny(words, `\'"`) && zshMatters(words) {
		l.nested(zshDequote(words), l.mode(cmd.reader))
	}
}

// redirectTarget reads a redirect's target: a file the command writes, or
// the file it reads as its standard input.
func (l *zshLexer) redirectTarget(cmd *zshCmd, lit string, isLit bool) {
	switch {
	case cmd.redirOut:
		l.z.wrote(lit, isLit)
	case cmd.redirIn && isLit:
		cmd.input = lit
	}
	cmd.redir, cmd.redirOut, cmd.redirIn = false, false, false
}

// prefixAssign keeps an assignment to PATH, path or HOME before the
// command word for endCommand, and reports it kept it. zsh 5.9 applies
// PATH=dir cmd to cmd's environment only: not to =name in cmd's own words
// or in later commands, only to code cmd runs (eval, a function, a nested
// zsh). An array (path=(...)) and one past zshMaxPrefix apply at once.
func (l *zshLexer) prefixAssign(raw, name string, cmd *zshCmd) bool {
	if name != "PATH" && name != "path" && name != "HOME" || len(cmd.prefix) >= zshMaxPrefix {
		return false
	}
	if strings.HasSuffix(raw, "=") && l.i < len(l.s) && l.s[l.i] == '(' {
		return false
	}
	cmd.prefix = append(cmd.prefix, raw)
	return true
}

// option reads a word given to a builtin that sets zsh options by name
// (setopt, unsetopt; set, emulate or zsh after -o or +o, zsh --name) for
// one that may turn on GLOB_SUBST: the option's name in any case and with
// any underscores, or its no form turned off. A name that cannot be read
// may be it. (emulate sh, ksh or csh turns GLOB_SUBST on and EQUALS off,
// so no =name comes of it.)
func (l *zshLexer) option(cmd *zshCmd, lit string, isLit bool) {
	name := cmd.name
	switch {
	case name == "setopt" || name == "unsetopt":
		if isLit && strings.HasPrefix(lit, "-") {
			return
		}
		l.optionName(lit, isLit, name == "unsetopt")
	case name == "set" || name == "emulate" || zshExecutable(path.Base(name)):
		if p := cmd.prev; len(p) >= 2 && (p[0] == '-' || p[0] == '+') && p[len(p)-1] == 'o' && strings.Trim(p[1:], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" {
			l.optionName(lit, isLit, p[0] == '+')
			return
		}
		if isLit && name != "set" && strings.HasPrefix(lit, "--") {
			l.optionName(lit[2:], true, false)
		}
	}
}

// optionName reads an option name a builtin turns on (off when inverted).
func (l *zshLexer) optionName(word string, literal, inverted bool) {
	if !literal || strings.ContainsAny(word, "*?[") {
		l.z.globSubst = true // a name that cannot be read, or setopt -m's pattern
		return
	}
	n := strings.Map(func(r rune) rune {
		switch {
		case r == '_' || r == '-':
			return -1
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return r
	}, word)
	if n == "globsubst" && !inverted || n == "noglobsubst" && inverted {
		l.z.globSubst = true
	}
}

// element reads an element of an array being assigned.
func (l *zshLexer) element(cmd *zshCmd, raw string) {
	switch cmd.arrayOf {
	case arrayPath:
		l.pathElement(raw)
	case arrayCode:
		l.nested(zshDequote(raw), l.mode(readerSame))
	}
}

// zshDirChangers change the working folder.
var zshDirChangers = map[string]bool{"cd": true, "chdir": true, "pushd": true, "popd": true}

// zshExecutable reports the name of a zsh executable: zsh, or zsh with a
// version (zsh5, zsh-5.9), not any word that starts with zsh (zshrc,
// zshtext.go).
func zshExecutable(base string) bool {
	v, ok := strings.CutPrefix(base, "zsh")
	if !ok {
		return false
	}
	if v == "" {
		return true
	}
	v = strings.TrimPrefix(v, "-")
	return v != "" && v[0] >= '0' && v[0] <= '9' && strings.Trim(v, "0123456789.") == ""
}

// zshParamName is the name of a word that is one parameter: $NAME,
// ${NAME}, "$NAME" or "${NAME}".
func zshParamName(raw string) string {
	raw = strings.TrimSuffix(strings.TrimPrefix(raw, `"`), `"`)
	name, n := plainParam(raw)
	if n != len(raw) {
		return ""
	}
	return name
}

// zshShellWord reports a word that is the user's shell, $SHELL.
func zshShellWord(raw string) bool {
	switch raw {
	case "$SHELL", "${SHELL}", `"$SHELL"`, `"${SHELL}"`:
		return true
	}
	return false
}

// argument reads a word after the command word for the names it sets.
func (l *zshLexer) argument(cmd *zshCmd, raw, lit string, isLit bool) {
	if cmd.runtime {
		// A program named at run time may be hash: hash zz=/path.
		if _, ok := assignmentName(raw); ok {
			l.z.facts.RuntimeTableEdit = true
		}
		if cmd.name == "" {
			return
		}
	}
	l.option(cmd, lit, isLit)
	if letters, ok := zshNameOptions[cmd.name]; ok {
		if p := cmd.prev; len(p) >= 2 && p[0] == '-' && strings.IndexByte(letters, p[len(p)-1]) >= 0 {
			l.setsName(lit, isLit)
		}
		return
	}
	switch name := cmd.name; {
	case cmd.env:
		if n, ok := assignmentName(raw); ok {
			l.assignWord(raw, n, cmd)
		}
	case zshDeclarers[name]:
		if !strings.HasPrefix(raw, "-") && !strings.HasPrefix(raw, "+") && strings.Contains(raw, "=") {
			l.assignment(raw, cmd)
		}
	case name == "set":
		if len(cmd.prev) >= 2 && (cmd.prev[0] == '-' || cmd.prev[0] == '+') && strings.HasSuffix(cmd.prev, "A") {
			l.setsName(lit, isLit)
		}
	case name == "getopts":
		// getopts optstring name [arg ...]: only the second word is a name.
		if cmd.args == 2 {
			l.setsName(lit, isLit)
		}
	case zshNameReaders[name]:
		switch {
		case strings.HasPrefix(raw, "-"):
		case !isLit && name == "read" && len(cmd.prev) >= 2 && cmd.prev[0] == '-' && strings.IndexByte(readValueOptions, cmd.prev[len(cmd.prev)-1]) >= 0:
			// read -t $T name: the option's value, not a name.
		default:
			l.setsName(lit, isLit)
		}
	case name == "printf" || name == "print":
		if cmd.prev == "-v" {
			l.setsName(lit, isLit)
		} else if v, ok := strings.CutPrefix(lit, "-v"); ok && isLit && v != "" {
			l.setsName(v, true)
		}
	case name == "hash":
		switch {
		case isLit && strings.HasPrefix(lit, "-") && lit != "--" && !strings.Contains(lit, "="):
			// hash -d name=dir names a directory, which =name never reads.
			cmd.hashDirs = cmd.hashDirs || strings.Contains(lit, "d")
		case strings.Contains(raw, "=") && !cmd.hashDirs:
			l.z.facts.TableEdit = true
		}
	case name == "for" || name == "select" || name == "foreach":
		if cmd.forIn || lit == "in" || strings.HasPrefix(raw, "(") {
			cmd.forIn = true
			return
		}
		l.setsName(lit, isLit)
	case name == "alias":
		if n, _, ok := strings.Cut(lit, "="); ok && isLit && n != "" {
			l.define(n)
		}
	case name == "function":
		if isLit && cmd.args == 1 {
			l.define(lit)
		}
	case name == "source" || name == ".":
		if cmd.args == 1 {
			l.z.runs(lit, isLit)
		}
	case name == "tee":
		if !isLit || !strings.HasPrefix(lit, "-") {
			l.z.wrote(lit, isLit)
		}
	case name == "git":
		// git -c name=value: an alias or helper whose value is a command
		// (alias.x=!cmd, core.pager) runs in sh.
		if cmd.prev == "-c" {
			if _, v, ok := strings.Cut(zshDequote(raw), "="); ok {
				if v = strings.TrimPrefix(strings.TrimSpace(v), "!"); zshMatters(v) {
					l.nested(v, rereadOther)
				}
			}
		}
	case zshExecutable(path.Base(name)):
		if isLit && !strings.HasPrefix(lit, "-") {
			l.z.runs(lit, true)
		}
	}
}

// assignment reads NAME=value, NAME+=value or NAME[k]=value given to a
// declarer, where NAME may be computed (export $n=value).
func (l *zshLexer) assignment(raw string, cmd *zshCmd) {
	if name, ok := assignmentName(raw); ok {
		l.assignWord(raw, name, cmd)
		return
	}
	if head, _, ok := strings.Cut(raw, "="); ok && strings.ContainsAny(head, "$`") {
		l.z.facts.PathEdit = true // a name that cannot be read may be PATH
	}
}

// zshFuncTables are zsh's tables of functions and aliases: an assignment
// to one defines a name whose value is code.
var zshFuncTables = map[string]bool{"functions": true, "aliases": true, "galiases": true, "saliases": true,
	"dis_functions": true, "dis_aliases": true, "dis_galiases": true, "dis_saliases": true}

// assignWord reads an assignment word raw to name: to PATH or path, the
// folders it adds; to HOME, a change to where $HOME places them; to the
// command table; to zsh's functions or aliases, a definition whose value
// is code. An array's elements follow when the value is empty and ( is
// next.
func (l *zshLexer) assignWord(raw, name string, cmd *zshCmd) {
	rest := raw[len(name):]
	key, subscripted := "", strings.HasPrefix(rest, "[")
	if subscripted {
		end := strings.IndexByte(rest, ']')
		key, rest = rest[1:end], rest[end+1:]
	}
	appending := strings.HasPrefix(rest, "+=")
	value := rest[strings.IndexByte(rest, '=')+1:]
	array := value == "" && l.i < len(l.s) && l.s[l.i] == '('
	if v := zshDequote(value); !subscripted && !appending && value != "" && !strings.ContainsAny(v, "$`") && len(v) <= zshMaxVarValue {
		l.z.setVar(name, v)
	}
	switch {
	case name == "PATH" || name == "path":
		switch {
		case array:
			cmd.arrayOf = arrayPath
		case name == "PATH" && subscripted:
			l.pathUnknown() // a slice of the text
		case value != "":
			l.pathValue(value, name == "PATH", appending)
		}
	case name == "HOME":
		l.z.homeEdit = true
	case name == "commands":
		l.z.facts.TableEdit = true
	case name == "options":
		// options[globsubst]=on, or a key or list that cannot be read.
		if k := zshDequote(key); !subscripted || strings.ContainsAny(k, "$`") || zshOption(k, "globsubst") {
			l.z.globSubst = true
		}
	case zshFuncTables[name]:
		if k := zshDequote(key); subscripted && k != "" && !strings.ContainsAny(k, "$`") {
			l.define(k)
		} else {
			l.z.allFuncs = true
		}
		if array {
			cmd.arrayOf = arrayCode
		} else if value != "" {
			l.nested(zshDequote(value), l.mode(readerSame))
		}
	}
}

// setsName records a name a builtin sets: one it cannot read may be PATH.
func (l *zshLexer) setsName(name string, literal bool) {
	if !literal {
		l.z.facts.PathEdit = true
		return
	}
	l.assigns(name)
}

// assigns records a name set to a value the read does not see (read,
// printf -v, a for loop, set -A, ${NAME::=...}).
func (l *zshLexer) assigns(name string) {
	switch {
	case name == "PATH" || name == "path":
		l.z.facts.PathEdit = true
	case name == "HOME":
		l.z.homeEdit = true
	case name == "commands":
		l.z.facts.TableEdit = true
	case zshFuncTables[name]:
		l.z.allFuncs = true
	}
}

// assignmentName is the name an assignment word sets: NAME=, NAME+=, or
// NAME[...]= and its += form.
func assignmentName(raw string) (string, bool) {
	k := 0
	for k < len(raw) && nameByte(raw[k]) {
		k++
	}
	if k == 0 || raw[0] >= '0' && raw[0] <= '9' {
		return "", false
	}
	rest := raw[k:]
	if strings.HasPrefix(rest, "[") {
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return "", false
		}
		rest = rest[end+1:]
	}
	if strings.HasPrefix(rest, "=") || strings.HasPrefix(rest, "+=") {
		return raw[:k], true
	}
	return "", false
}

// sub reads the code of a command or process substitution, up to close,
// with mode how the command around it reads its text again. It reports
// quoted text that matters which was not read again.
func (l *zshLexer) sub(close byte, mode zshReread) bool {
	if l.depth+1 > zshMaxDepth {
		l.z.flat = true
		return false
	}
	in := zshLexer{z: l.z, s: l.s, i: l.i, zsh: l.zsh, reread: mode, depth: l.depth + 1, delims: l.delims}
	in.code(close)
	l.i = in.i
	return in.unhandled
}

// single reads a single-quoted string, from its quote.
func (l *zshLexer) single(w *zshWord) {
	s := l.s
	from := l.i + 1
	end := strings.IndexByte(s[from:], '\'')
	if end < 0 {
		end = len(s) - from
	}
	text := s[from : from+end]
	n := copy(w.lit[w.n:], text)
	w.n += n
	w.long = w.long || n < len(text)
	w.quoted = w.quoted || zshMatters(text)
	l.i = min(from+end+1, len(s))
}

// dq reads double-quoted text up to and over term (0 for the end of the
// text, as in a here-document's body): no = in it starts a word, but its
// substitutions are code.
func (l *zshLexer) dq(w *zshWord, mode zshReread, term byte) {
	s := l.s
	from := l.i
	defer func() { w.quoted = w.quoted || zshMatters(s[from:min(l.i, len(s))]) }()
	for l.i < len(s) && !l.z.done() {
		switch c := s[l.i]; {
		case c == term && term != 0:
			l.i++
			return
		case c == '\\':
			if l.i+1 < len(s) && strings.IndexByte("$`\"\\\n", s[l.i+1]) >= 0 {
				w.add(s[l.i+1])
				l.i += 2
				continue
			}
			w.add(c)
			l.i++
		case c == '$':
			l.dollar(w, mode, true)
		case c == '`':
			w.expand = true
			l.i++
			w.quoted = l.sub('`', mode) || w.quoted
		default:
			w.add(c)
			l.i++
		}
	}
}

// dollar reads an expansion from its $: a command substitution, a
// parameter, arithmetic, or (outside double quotes) $'...' and $"...".
func (l *zshLexer) dollar(w *zshWord, mode zshReread, inDQ bool) {
	s := l.s
	w.expand = true
	if l.i+1 >= len(s) {
		l.i++
		return
	}
	if l.rec >= zshMaxDepth {
		l.z.flat = true
		return
	}
	l.rec++
	defer func() { l.rec-- }()
	switch s[l.i+1] {
	case '(':
		if l.i+2 < len(s) && s[l.i+2] == '(' {
			l.i += 3
			l.arith('(', 2)
			return
		}
		l.i += 2
		w.quoted = l.sub(')', mode) || w.quoted
	case '{':
		l.i += 2
		w.quoted = l.param(mode, inDQ) || w.quoted
	case '[':
		l.i += 2
		l.arith('[', 1)
	case '\'':
		if inDQ {
			l.i++
			return
		}
		from := l.i + 2
		l.i = from
		for l.i < len(s) && s[l.i] != '\'' {
			if s[l.i] == '\\' {
				l.i++
			}
			l.i++
		}
		w.quoted = w.quoted || zshMatters(s[from:min(l.i, len(s))])
		l.i++
	case '"':
		if inDQ {
			l.i++
			return
		}
		l.i += 2
		l.dq(w, mode, '"')
	default:
		l.i++ // $name: its letters are read as the word's own
	}
}

// param reads a ${...} expansion after its ${, up to and over its }. An =
// in it starts a word unless it is quoted, by quotes in it or by double
// quotes around it (inDQ). It reports quoted text that matters which was
// not read again.
func (l *zshLexer) param(mode zshReread, inDQ bool) bool {
	s := l.s
	l.paramAssigns()
	// The pattern of ${x#p}, ${x%p}, ${x:#p} or ${x/p/r} is not a word:
	// zsh expands no =name in it (the replacement r is one).
	pat, kind := paramPattern(s, l.i)
	inPat := false
	var q zshWord
	for l.i < len(s) && !l.z.done() {
		if l.i == pat {
			inPat = true
			l.i = paramPatternBody(s, pat, kind)
			continue
		}
		switch c := s[l.i]; c {
		case '}':
			l.i++
			return q.quoted
		case '/':
			if inPat && kind == '/' {
				inPat = false
			}
			l.i++
		case '\\':
			if l.i+1 < len(s) {
				q.quoted = q.quoted || zshMatters(s[l.i+1:l.i+2])
			}
			l.i += 2
		case '\'':
			if inDQ {
				l.i++
				continue
			}
			l.single(&q)
		case '"':
			l.i++
			l.dq(&q, mode, '"')
		case '$':
			l.dollar(&q, mode, inDQ)
		case '`':
			l.i++
			q.quoted = l.sub('`', mode) || q.quoted
		case '=':
			switch {
			case inDQ:
				q.quoted = true
			case inPat:
			case l.zsh:
				l.ref(l.i)
			}
			l.i++
		case ':':
			// In ${...} a : after a nested ${x} starts a modifier too.
			if !inDQ && !inPat && (modifierColon(s, l.i) || s[l.i-1] == '}') {
				l.colon(l.i)
			}
			l.i++
		default:
			l.i++
		}
	}
	return q.quoted
}

// paramPattern finds, in the ${...} whose text starts at s[j] (after its
// ${), the operator of a pattern: ${x#p}, ${x##p}, ${x%p}, ${x%%p},
// ${x:#p} (kind '#') or ${x/p/r}, ${x//p/r}, ${x:/p/r} (kind '/'). It
// returns the operator's index, or -1: a name it cannot read has none.
func paramPattern(s string, j int) (int, byte) {
	if j < len(s) && s[j] == '(' { // flags
		end := strings.IndexByte(s[j:min(len(s), j+64)], ')')
		if end < 0 {
			return -1, 0
		}
		j += end + 1
	}
	for j < len(s) && strings.IndexByte("^=~+", s[j]) >= 0 {
		j++
	}
	if j < len(s) && s[j] == '#' && j+1 < len(s) && (nameByte(s[j+1]) || s[j+1] == '{' || s[j+1] == '$') {
		j++ // ${#name}: the length
	}
	switch {
	case j < len(s) && nameByte(s[j]):
		for j < len(s) && nameByte(s[j]) {
			j++
		}
	case j < len(s) && strings.IndexByte("@*#?-$!", s[j]) >= 0:
		j++
	default:
		return -1, 0
	}
	if j < len(s) && s[j] == '[' {
		end := strings.IndexByte(s[j:min(len(s), j+256)], ']')
		if end < 0 {
			return -1, 0
		}
		j += end + 1
	}
	switch {
	case j >= len(s):
	case s[j] == '#' || s[j] == '%':
		return j, '#'
	case s[j] == '/':
		return j, '/'
	case s[j] == ':' && j+1 < len(s) && (s[j+1] == '#' || s[j+1] == '/'):
		return j, s[j+1]
	}
	return -1, 0
}

// paramPatternBody is the index past the operator at s[j] (paramPattern)
// where the pattern starts: past ##, %%, :#, //, :/ and a /# or /% anchor.
func paramPatternBody(s string, j int, kind byte) int {
	if s[j] == ':' {
		j++
	}
	j++
	if j < len(s) && (s[j] == s[j-1] || kind == '/' && (s[j] == '#' || s[j] == '%')) {
		j++
	}
	return j
}

// regexOperator reports the =~ at s[i], a word of its own: in [[ ... ]] it
// is the regex operator, not =name.
func regexOperator(s string, i int) bool {
	return i+1 < len(s) && s[i+1] == '~' && (i+2 == len(s) || strings.IndexByte(" \t\r\n", s[i+2]) >= 0)
}

// modifierColon reports a : at s[i] that may start a modifier (:s/l/r/,
// :gs, :h): one after a parameter's name ($x:, ${x:, $x[1]:, ${(f)x:,
// $1:), after another modifier ($x:h:, $x:s/a/b/:) or in a glob qualifier
// (*(:s/a/b/)). One after a plain word (db:seed, node:slim, app:status) or
// a closed ${x} starts none: zsh keeps it as text.
func modifierColon(s string, i int) bool {
	j := i
	for n := 0; n < maxNameRun; n++ {
		k := j
		for k > 0 && j-k < maxNameRun && nameByte(s[k-1]) {
			k--
		}
		if k == j {
			// No name before the colon.
			switch {
			case j == 0:
				return false
			case strings.IndexByte("])/(", s[j-1]) >= 0:
				return true
			case j >= 2 && s[j-1] == '&' && s[j-2] == ':': // :&, the last :s again
				j -= 2
				continue
			case j >= 2 && strings.IndexByte("@*#?!-$", s[j-1]) >= 0 && s[j-2] == '$':
				return true
			}
			return false
		}
		if j-k >= maxNameRun {
			return true
		}
		f := k
		for f > 0 && k-f < 4 && strings.IndexByte("~^=+#", s[f-1]) >= 0 {
			f--
		}
		switch {
		case f > 0 && s[f-1] == '$', f >= 2 && s[f-1] == '{' && s[f-2] == '$', f > 0 && s[f-1] == ')':
			return true
		case k > 0 && s[k-1] == ':':
			j = k - 1
			continue
		}
		return false
	}
	return true
}

// paramAssigns reads the head of a ${...} at l.i for an assignment to the
// parameter: ${PATH::=...}, ${path:=...}, ${(P)n::=...}.
func (l *zshLexer) paramAssigns() {
	s, j := l.s, l.i
	computed := false
	if j < len(s) && s[j] == '(' {
		end := strings.IndexByte(s[j:min(len(s), j+64)], ')')
		if end < 0 {
			return
		}
		computed = strings.Contains(s[j:j+end], "P")
		j += end + 1
	}
	for j < len(s) && strings.IndexByte("^~=+", s[j]) >= 0 {
		j++
	}
	k := j
	for k < len(s) && k-j < 64 && nameByte(s[k]) {
		k++
	}
	name := s[j:k]
	if k < len(s) && s[k] == '[' {
		end := strings.IndexByte(s[k:min(len(s), k+256)], ']')
		if end < 0 {
			return
		}
		k += end + 1
	}
	rest := s[k:]
	if !strings.HasPrefix(rest, "=") && !strings.HasPrefix(rest, ":=") && !strings.HasPrefix(rest, "::=") {
		return
	}
	if computed {
		l.z.facts.PathEdit = true
		return
	}
	l.assigns(name)
}

// arith reads arithmetic up to the bracket that closes depth open ones: no
// = in it starts a word, but its substitutions are code.
func (l *zshLexer) arith(open byte, depth int) {
	s := l.s
	shut := byte(')')
	if open == '[' {
		shut = ']'
	}
	var q zshWord
	for l.i < len(s) && depth > 0 && !l.z.done() {
		switch c := s[l.i]; c {
		case open:
			depth++
			l.i++
		case shut:
			depth--
			l.i++
		case '\'':
			l.single(&q)
		case '"':
			l.i++
			l.dq(&q, l.reread, '"')
		case '$':
			l.dollar(&q, l.reread, false)
		case '`':
			l.i++
			q.quoted = l.sub('`', l.reread) || q.quoted
		case '\\':
			l.i += 2
		default:
			l.i++
		}
	}
	if q.quoted {
		l.unhandled = true
	}
}

// group reads a glob qualifier or pattern group in a word, after its (, up
// to and over its ): its quoted text is read again as code, as the e and +
// qualifiers run it.
func (l *zshLexer) group(w *zshWord) {
	s := l.s
	depth := 1
	mode := rereadOther
	if l.zsh {
		mode = rereadZsh
	}
	for l.i < len(s) && depth > 0 && !l.z.done() {
		switch c := s[l.i]; c {
		case '(':
			depth++
			l.i++
		case ')':
			depth--
			l.i++
		case '\'', '"':
			from := l.i
			var q zshWord
			if c == '\'' {
				l.single(&q)
			} else {
				l.i++
				l.dq(&q, mode, '"')
			}
			if q.quoted {
				l.nested(zshDequote(s[from:min(l.i, len(s))]), mode)
			}
		case '$':
			l.dollar(w, mode, false)
		case '`':
			l.i++
			w.quoted = l.sub('`', mode) || w.quoted
		case '\\':
			l.i += 2
		case '=':
			if l.zsh {
				l.ref(l.i)
			}
			l.i++
		case ':':
			l.colon(l.i) // a qualifier's modifier
			l.i++
		case '\n', ' ', '\t', ';', '|', '&':
			return // not a group after all: the word ends here
		default:
			l.i++
		}
	}
}

// docDelim reads a here-document's delimiter word, after <<.
func (l *zshLexer) docDelim() zshDoc {
	s := l.s
	for l.i < len(s) && (s[l.i] == ' ' || s[l.i] == '\t') {
		l.i++
	}
	from := l.i
	for l.i < len(s) && strings.IndexByte(" \t\r\n;&|()<>", s[l.i]) < 0 {
		switch s[l.i] {
		case '\'', '"':
			q := s[l.i]
			l.i++
			for l.i < len(s) && s[l.i] != q {
				l.i++
			}
		case '\\':
			l.i++
		}
		l.i++
	}
	raw := s[from:min(l.i, len(s))]
	return zshDoc{delim: zshDequote(raw), quoted: strings.ContainsAny(raw, `'"\`)}
}

// docs reads the bodies of a line's here-documents, from l.i (the start of
// the next line), and steps over them. A body a reader reads is read again
// as code; another unquoted body's substitutions are code.
func (l *zshLexer) docs(docs []zshDoc) {
	s := l.s
	for _, d := range docs {
		from, end := l.i, len(s)
		for l.i < len(s) {
			at := l.i
			line := s[l.i:]
			if eol := strings.IndexByte(line, '\n'); eol >= 0 {
				line = line[:eol]
				l.i += eol + 1
			} else {
				l.i = len(s)
			}
			if d.strip {
				line = strings.TrimLeft(line, "\t")
			}
			if line == d.delim {
				end = at
				break
			}
		}
		body := s[from:end]
		switch mode := l.mode(d.pipe.reader); {
		case mode != rereadNone:
			if !d.quoted {
				body = zshDocDequote(body)
			}
			l.nested(body, mode)
		case !d.quoted:
			in := zshLexer{z: l.z, s: body, zsh: l.zsh, depth: l.depth + 1}
			var q zshWord
			in.dq(&q, rereadNone, 0)
			if q.quoted || in.unhandled {
				d.pipe.pending, l.unhandled = true, true
			}
		case zshMatters(body):
			d.pipe.pending, l.unhandled = true, true
		}
		if l.z.done() {
			return
		}
	}
}

// colon records the delimiter of a zsh :s modifier (:s/l/r/, :gs, :fs,
// :ws) whose : is at s[i]: any character may be one, a letter too.
func (l *zshLexer) colon(i int) {
	if d, ok := substDelimiter(l.s, i); ok {
		l.delims[d] = true
	}
}

// ref reads the = at s[i], unquoted where zsh runs the text, and gives
// Visit the ref it may start. Two kinds start none: an = that follows a
// name's letters (x=value, --flag=value, arr[k]=value), unless the letters
// are a parameter's ($u=name, $x:e=name, $~u=name, which may come out
// empty) or the delimiter of a :s modifier seen before (${x:sqaq=nameq});
// and the operator of ${name:=word} or ${name::=word}. In ==name the first
// = would start the name =name, which no program has; the second is read
// on its own.
func (l *zshLexer) ref(i int) {
	s := l.s
	if afterName(s, i, &l.delims) || assignOperator(s, i) || i+1 < len(s) && s[i+1] == '=' {
		return
	}
	l.z.visit(s, i+1)
}

// visit reads the name after an = from s[i:] and gives Visit the ref.
func (z *zshReading) visit(s string, i int) {
	limit := max(z.r.MaxName, 1)
	b := z.buf[:0]
	open := false
read:
	for ; i < len(s) && len(b) < limit; i++ {
		switch c := s[i]; {
		case c == '\'' || c == '"' || c == '}':
			// Quotes, and the } that closes ${x:-=}: zsh reads the name
			// on past it (${x:-=}ls is =ls).
		case c == '\\':
			if i+1 < len(s) && s[i+1] != '\n' {
				b = append(b, foldByte(s[i+1]))
			}
			i++
		case c == '$' || c == '`' || c == '{':
			open = true
			break read
		case strings.IndexByte(" \t\r\n;&|()<>=", c) >= 0:
			// An = ends what a name is read for: no OpenBox program's name
			// holds one, and the next ref starts there.
			break read
		default:
			b = append(b, foldByte(c))
		}
	}
	z.buf = b
	if len(b) == 0 && !open {
		return
	}
	z.facts.Refs = true
	if z.r.Visit(ZshEqualsRef{Name: b, Open: open}) {
		z.facts.Stopped = true
	}
}

func foldByte(c byte) byte {
	if FoldsCase && c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// flatRefs reads s flat, for a text nested past what the read follows:
// every = that may start a word, quoted or not, is a ref.
func (z *zshReading) flatRefs(s string) {
	var delims [256]bool
	for i := 0; i < len(s) && !z.facts.Stopped; i++ {
		switch s[i] {
		case ':':
			if d, ok := substDelimiter(s, i); ok && modifierColon(s, i) {
				delims[d] = true
			}
		case '=':
			if afterName(s, i, &delims) || assignOperator(s, i) || i+1 < len(s) && s[i+1] == '=' {
				continue
			}
			z.visit(s, i+1)
		}
	}
}

// substDelimiter is the delimiter of a zsh :s modifier (:s/l/r/, :gs,
// :fs, :ws) whose : is at s[i]: any character may be one, a letter too.
func substDelimiter(s string, i int) (byte, bool) {
	j := i + 1
	for j < len(s) && strings.IndexByte("gfwW", s[j]) >= 0 {
		j++
	}
	if j+1 < len(s) && s[j] == 's' {
		return s[j+1], true
	}
	return 0, false
}

// maxNameRun bounds how far back afterName reads a name or a modifier; a
// longer one is not ruled out.
const maxNameRun = 128

// afterName reports an = at s[i] that follows a name's letters (x=,
// --flag=, arr[k]=), so zsh reads it in the middle of a word, unless those
// letters are a parameter's, or the last one is a :s modifier's delimiter.
// A parameter is $name, with any of the flags ~ ^ = between the $ and the
// name, a subscript after it and a run of modifiers (:e, :q, :l, :a, :h2)
// after that: $x:e=name and $~u=name come out empty when the value does.
func afterName(s string, i int, delims *[256]bool) bool {
	if i == 0 || delims[s[i-1]] {
		return false
	}
	j := i
	// Step back over modifiers, :[letters digits &]+ each, that follow a
	// name or a subscript.
	for n := 0; n < maxNameRun; n++ {
		k := j
		for k > 0 && j-k < maxNameRun && (isLetter(s[k-1]) || s[k-1] >= '0' && s[k-1] <= '9' || s[k-1] == '&') {
			k--
		}
		if k == j || k < 2 || s[k-1] != ':' || !nameByte(s[k-2]) && s[k-2] != ']' {
			break
		}
		j = k - 1
	}
	if s[j-1] == ']' { // a subscript: arr[k]=
		open := j - 2
		for open >= 0 && j-open < maxNameRun && s[open] != '[' && strings.IndexByte(" \t\n=", s[open]) < 0 {
			open--
		}
		if open < 0 || s[open] != '[' {
			return false
		}
		j = open
	}
	k := j
	for k > 0 && j-k < maxNameRun && nameByte(s[k-1]) {
		k--
	}
	if k == j || j-k >= maxNameRun {
		return false
	}
	// Flags between the $ and the name: $~u, $^u, $=u.
	f := k
	for f > 0 && k-f < 4 && strings.IndexByte("~^=", s[f-1]) >= 0 {
		f--
	}
	return f == 0 || s[f-1] != '$'
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// assignOperator reports the = at s[i] of ${name:=word} or
// ${name::=word}: the operator, not the start of the word.
func assignOperator(s string, i int) bool {
	j := i
	for n := 0; n < 2 && j > 0 && s[j-1] == ':'; n++ {
		j--
	}
	if j == i {
		return false
	}
	k := j
	for k > 0 && j-k < maxNameRun && nameByte(s[k-1]) {
		k--
	}
	return k < j && k >= 2 && s[k-2:k] == "${"
}

func nameByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// zshDequote is a word with its quotes removed, as a shell that reads it
// again sees its text: single-quoted text as written, double-quoted text
// with its backslash escapes undone, $'...' with its common escapes, and a
// backslash outside quotes removed. Expansions are kept as written.
func zshDequote(w string) string {
	if len(w) >= 2 && w[len(w)-1] == w[0] {
		inner := w[1 : len(w)-1]
		if (w[0] == '\'' && !strings.ContainsRune(inner, '\'')) || (w[0] == '"' && !strings.ContainsAny(inner, `"\`)) {
			return inner
		}
	}
	if !strings.ContainsAny(w, `'"\`) {
		return w
	}
	var b strings.Builder
	b.Grow(len(w))
	for i := 0; i < len(w); i++ {
		switch c := w[i]; {
		case c == '\'':
			end := strings.IndexByte(w[i+1:], '\'')
			if end < 0 {
				end = len(w) - i - 1
			}
			b.WriteString(w[i+1 : i+1+end])
			i += end + 1
		case c == '$' && i+1 < len(w) && w[i+1] == '\'':
			for i += 2; i < len(w) && w[i] != '\''; i++ {
				if w[i] == '\\' && i+1 < len(w) {
					i++
					switch w[i] {
					case 'n':
						b.WriteByte('\n')
					case 't':
						b.WriteByte('\t')
					default:
						b.WriteByte(w[i])
					}
					continue
				}
				b.WriteByte(w[i])
			}
		case c == '"':
			for i++; i < len(w) && w[i] != '"'; i++ {
				if w[i] == '\\' && i+1 < len(w) && strings.IndexByte("$`\"\\\n", w[i+1]) >= 0 {
					i++
					if w[i] == '\n' {
						continue
					}
				}
				b.WriteByte(w[i])
			}
		case c == '\\':
			if i+1 < len(w) && w[i+1] != '\n' {
				b.WriteByte(w[i+1])
			}
			i++
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// zshDocDequote is an unquoted here-document's body as the shell that
// reads it sees it: \$, \` and \\ undone and line continuations removed.
func zshDocDequote(body string) string {
	if !strings.Contains(body, `\`) {
		return body
	}
	var b strings.Builder
	b.Grow(len(body))
	for i := 0; i < len(body); i++ {
		if body[i] == '\\' && i+1 < len(body) && strings.IndexByte("$`\\\n", body[i+1]) >= 0 {
			i++
			if body[i] == '\n' {
				continue
			}
		}
		b.WriteByte(body[i])
	}
	return b.String()
}
