// Package shellcmd turns a shell command string into the commands it runs:
// every call becomes a canonical argv with its wrappers stripped and its flags
// canonicalised, or the parse says plainly that it cannot tell. It also lists
// the files a command writes, read from the same syntax tree.
//
// Nothing here ever answers "safe" for something it could not read: a parse
// failure, an eval of a non-literal, a command over 256 KiB, a nested shell
// past depth 3, or an expansion that may run code of its own (a zsh glob
// qualifier, arithmetic over an unknown value) sets Unavailable, and a word
// built from an expansion is marked non-literal so a rule that reads it can
// say it could not tell.
//
// Words are read the way the shell expands them: an unquoted brace expansion
// ({a,b}, {1..3}) becomes each of its words (more than maxBraceWords makes
// the word non-literal), a leading ~ or ~name becomes that home (a name the
// user database does not know makes the word non-literal), and a word with
// an unquoted *, ? or [...] is a glob whose matches lie in its literal
// directory (Call.Glob). No reader ever sees the raw text of a brace or a
// tilde, and a path reader takes a glob's directory, not its text.
package shellcmd

import (
	"bytes"
	"maps"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"

	"github.com/openbox-ai/openbox-shift-left/internal/shellcomment"
)

// MaxCommandLen is the longest command parsed: far beyond any real one (a
// here-document writing a source file is tens of KiB), so only a
// pathological command is not read.
const MaxCommandLen = 256 << 10

// maxDepth bounds re-parsed scripts (sh -c, eval, heredoc scripts).
const maxDepth = 3

// Reasons Parsed.Unavailable carries.
const (
	ReasonTooLong       = "command over 256 KiB"
	ReasonParseFailure  = "parse failure"
	ReasonEval          = "eval or dynamic source"
	ReasonTooDeep       = "nested shell too deep"
	ReasonNonLiteralSh  = "non-literal shell script"
	ReasonNonLiteralDoc = "non-literal heredoc script"
	ReasonUnvisited     = "command not reached by the parser"
	// ReasonCodeExpansion is a word or expression the shell may run code
	// from while expanding it (runsHiddenCode): a zsh glob qualifier, or
	// arithmetic that evaluates a value not known to be an integer.
	ReasonCodeExpansion = "expansion that may run code"
)

// Redirect is one redirection on a call.
type Redirect struct {
	Op string // ">", ">>", "<", "&>", "&>>", ">|", ">&", "<&", "<>", "<<", "<<-", "<<<"
	// Fd is the explicit descriptor ("2" in 2>), empty when none.
	Fd      string
	Target  string
	Literal bool
	// Glob reports a literal Target holding an unquoted *, ? or [...]: the
	// shell writes the one file it matches. GlobDir is the directory every
	// match lies in (globDir).
	Glob    bool
	GlobDir string
	// LoopTargets is set for an output redirect whose Target is not literal
	// only because it names the variables of enclosing for loops over
	// literal words (loopWords), as in for f in a b; do … > "out-$f.txt":
	// the exact target of each pass, the variables replaced by each
	// combination of their loops' words (out-a.txt, out-b.txt). Nil for any
	// other target: an environment variable, an assignment, a substitution,
	// a value read at run time, or a variable the loop body may reassign.
	LoopTargets []string
}

// Call is one command a shell string runs.
type Call struct {
	// Argv is the command after wrappers are stripped. A non-literal word is
	// kept in its source form and listed in NonLiteral.
	Argv []string
	// Name is the basename of Argv[0] (either path separator), lower-cased and
	// without a .exe, .com, .bat or .cmd suffix, so GIT and git.exe read as
	// git; empty when Argv[0] is not literal.
	Name string
	// Flags holds canonical flag names ("r" for -r, -R and --recursive) for the
	// commands with a flag table, and the words verbatim for any other.
	Flags map[string]bool
	// FlagArgs holds the values of the flags that take one.
	FlagArgs map[string][]string
	Operands []string
	// Wrappers lists what was stripped, outermost first: "sudo", "env",
	// "timeout", "xargs", "bash -c", "VAR=" for a leading assignment, …
	Wrappers []string
	// Source is the command as the script that runs it spells it, with its
	// assignments, wrappers and redirects, and without a here-document's body.
	Source string
	// launched is the command from each program that runs it on, in the normal
	// form of Spellings: "sudo -n rm x" of FOO=1 /usr/bin/sudo -n rm x.
	launched []string
	// Cwd is the directory the call runs in; empty when a cd to a non-literal
	// made it unknown.
	Cwd       string
	Redirects []Redirect
	// PipeFrom is the call whose output this call reads through a pipe.
	PipeFrom *Call
	// Literal reports that every word of Argv is literal.
	Literal    bool
	NonLiteral []int
	// Substitutions lists, per Argv index, the commands run inside a $(…),
	// `…`, <(…) or >(…) in that word.
	Substitutions map[int][]string
	// Heredoc is the here-document fed to the call, when it is literal.
	Heredoc string
	// HeredocTexts are all here-documents of the call, also those that are not
	// literal: then with a NUL for each expansion.
	HeredocTexts []string
	// Homes are the values a prefix assignment (NAME=v cmd) or an env
	// wrapper (env NAME=v cmd) gives a home variable for this call only.
	Homes []HomeAssign
	// ClearsEnv reports an env wrapper that removes every variable from the
	// environment the call runs in (-i); UnsetVars are the names an env
	// wrapper removes (-u NAME). A home the call would have inherited is gone.
	ClearsEnv bool
	UnsetVars []string
	// Captured reports a call whose standard output may go somewhere other
	// than its own redirects and pipe say: it runs inside a command or
	// process substitution, a compound command that is piped or redirected,
	// a function body, or a nested script. A call that is not captured,
	// with no redirect and no reader, writes to the terminal.
	Captured bool
	// Repeats reports a call in the body of a loop or a function, which can
	// run more than once.
	Repeats bool
	// Ran reports a call that runs when the command does, as far as its text can
	// tell: one in a plain sequence (;, a pipe, a group, && after a cd or the
	// like), with nothing before it that could end the shell.
	Ran bool
	// Shows reports an option before the subcommand that has the call run
	// nothing (npm --help test).
	Shows bool
	// Chain are the numbers of the && chains that a call of a plain sequence is in,
	// the innermost last. A call ran when a later one in that chain runs.
	Chain []int
	// Pipes are the sides of the pipes that the call is in: 2n for the left one of
	// pipe n and 2n+1 for the right one, which run at the same time.
	Pipes []int
	// Reorders reports a call that may run after one that follows it in the text: in
	// a loop, a function or the background.
	Reorders bool
	// placeholders are the texts that xargs -I replaces in its words.
	placeholders []string
	// Vars are the variables this call is given on its own command line: a
	// prefix assignment (NAME=v cmd), an env wrapper's NAME=v, and those of a
	// wrapper that runs it (NAME=v sh -c 'cmd', NAME=v env -S 'cmd').
	Vars []VarAssign
	// InputScript reports a call that is, or was read out of, a command line
	// that xargs builds from its input: a shell run with no script of its own
	// (xargs sh -c) or with one that holds the replacement string
	// (xargs -I{} sh -c '{}'), env -S, eval, and cmd or PowerShell given the
	// replacement string. The text of what runs is not in the call.
	InputScript bool

	// DirectNameStart and DirectNameEnd bound the executable's original word
	// in the outer script, for direct calls only. Zero end means no span.
	DirectNameStart, DirectNameEnd int
	// HeredocStart and HeredocEnd bound the call's last here-document in
	// the outer script: its body and closing delimiter, for a call of the
	// outer script only. Heredoc is the body's value. Zero end means no
	// span.
	HeredocStart, HeredocEnd int

	possibleDirs []string // alternative locations for effect analysis when Cwd is unknown
	opIdx        []int
	flagArgIdx   map[string][]int
	nonLit       map[int]bool
	carried      map[int]bool // Argv indexes of words read through a carried local
	// globs are the Argv indexes of the literal words that hold an unquoted
	// *, ? or [...], each with the directory its matches lie in (globDir).
	globs map[int]string
	// loaderSet reports a call that may run after the command changed what an
	// interpreter loads (changesInterpreter), or defined a function that takes
	// its place: a system path no longer says which program runs.
	loaderSet bool
	// home is the user's home the command was parsed for, which an inline
	// program's ~ expands to.
	home string
}

// OperandLiteral reports whether Operands[i] is literal.
func (c Call) OperandLiteral(i int) bool {
	if i < 0 || i >= len(c.opIdx) {
		return false
	}
	return !c.nonLit[c.opIdx[i]]
}

// FlagArgLiteral reports whether FlagArgs[flag][i] is literal.
func (c Call) FlagArgLiteral(flag string, i int) bool {
	idx := c.flagArgIdx[flag]
	if i < 0 || i >= len(idx) {
		return false
	}
	return !c.nonLit[idx[i]]
}

// Glob reports whether Argv[k] is a pattern the shell matches against file
// names (an unquoted *, ? or [...]), and the directory every match lies in:
// the word's text before the segment holding the first metacharacter, with
// a ".." after it applied (*/../x lies in ..). A glob word is literal text,
// but it names the files it matches, not itself: a reader of paths takes the
// directory, never the word, as where the call reaches.
func (c Call) Glob(k int) (dir string, ok bool) {
	dir, ok = c.globs[k]
	return dir, ok
}

// OperandGlob is Glob for Operands[i].
func (c Call) OperandGlob(i int) (string, bool) {
	if i < 0 || i >= len(c.opIdx) {
		return "", false
	}
	return c.Glob(c.opIdx[i])
}

// FlagArgGlob is Glob for FlagArgs[flag][i].
func (c Call) FlagArgGlob(flag string, i int) (string, bool) {
	idx := c.flagArgIdx[flag]
	if i < 0 || i >= len(idx) {
		return "", false
	}
	return c.Glob(idx[i])
}

// FlagArgIndexes are the Argv indexes of FlagArgs[flag], in order.
func (c Call) FlagArgIndexes(flag string) []int { return slices.Clone(c.flagArgIdx[flag]) }

// Carried reports whether Argv[k] was read through a variable whose value was
// kept past a command that only might have changed it (state.carried).
func (c Call) Carried(k int) bool { return c.carried[k] }

// NameLiteral reports whether the command name itself is literal.
func (c Call) NameLiteral() bool { return len(c.Argv) > 0 && !c.nonLit[0] }

// Parsed is the result of Parse.
type Parsed struct {
	Calls       []Call
	Unavailable bool
	Reason      string
	// Assigned lists the variable names the command sets anywhere, in
	// nested scripts too: a leading or bare assignment (NAME=v), an env
	// wrapper's NAME=v, and a declaration builtin (export, declare, typeset,
	// local, readonly), with or without a value. A name built from an
	// expansion is not listed.
	Assigned []string
	// Homes are the values the command gives the shell itself for a
	// variable that names a home (HomeVars): a bare assignment or a
	// declaration such as export, in order.
	Homes []HomeAssign
	// HomeEdits reports a construct that may change or cancel a variable by
	// a route Homes does not record: a for or select loop variable, an
	// assignment inside an arithmetic expression or a ${NAME:=value}
	// expansion, or a name reference (declare -n). It is set for any variable
	// name, not only a home variable, since a reference can point at one.
	HomeEdits bool
	// UnreadAssign reports a declaration builtin given a name built from an
	// expansion (export $(cat .env)), which Assigned cannot list.
	UnreadAssign bool
	// Vars are the variables a bare assignment (NAME=v) or a declaration
	// builtin (export NAME=v) sets, anywhere in the command. Their order and
	// scope are not recorded: a reader that needs to know whether a call
	// sees one takes it as seen.
	Vars []VarAssign
	// Flat reports, syntactically, a command of simple commands joined only
	// by ;, &&, || and pipes: no compound command, function, declaration
	// builtin, background job, command or process substitution, or nested
	// script. In a flat command each call reading a pipe has PipeFrom set;
	// what builtins (exec, trap, alias, read, ...) or expansions such as $_
	// do at run time is the reader's to judge. False when the parse is
	// unavailable.
	Flat bool
	// Background reports a part that can keep running after the command: a
	// background job or a coprocess, in nested scripts too.
	Background bool
	// Declarations are the commands that are no Call, in order.
	Declarations []Declaration
}

// HomeVars are the variables that say where a tool keeps its own files:
// the user's home, and the homes of OpenBox, Codex and Claude Code.
var HomeVars = []string{"HOME", "USERPROFILE", "OPENBOX_HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR"}

// ShellInitVars name a script a shell runs on its own before the command it
// was given (bash's BASH_ENV, sh's ENV, zsh's ZDOTDIR): a command that sets
// one has a script nothing in its text shows running first.
var ShellInitVars = []string{"BASH_ENV", "ENV", "ZDOTDIR", "SHELLOPTS", "BASHOPTS", "PROMPT_COMMAND"}

// VarAssign is one variable a command sets. Value is the value when Literal is
// true; when it is not, the value cannot be read and Value is no more than a
// hint (the word's source text, or empty).
type VarAssign struct {
	Name    string
	Value   string
	Literal bool
}

// HomeAssign is one value a command gives a home variable.
type HomeAssign struct {
	Name  string
	Value string
	// Literal is false when the value cannot be read. A value may name
	// the environment's temporary directory ($TMPDIR, and $TEMP or $TMP on
	// Windows) or a mktemp result; both are read.
	Literal bool
	// Exported is set by export, a prefix assignment or env: the value
	// reaches the programs the command runs. HOME is always exported.
	Exported bool
	// At is the index in Parsed.Calls of the first call the value can
	// reach (a bare assignment or a declaration only).
	At int
}

// Declaration is an export, declare, local or readonly command or an assignment
// on its own, which is no Call, or a shell whose script's commands are the Calls.
type Declaration struct {
	// At is the index in Parsed.Calls of the first call after it.
	At int
	// Until is the index of the first call that is not in a Shell's script.
	Until int
	// Spellings are the ways to write it (Call.Spellings).
	Spellings []string
	Ran       bool  // Call.Ran
	Chain     []int // Call.Chain
	Pipes     []int // Call.Pipes
	Reorders  bool  // Call.Reorders
	// Shell is set for a shell, and the like (bash -lc '...', eval).
	Shell bool
}

// onPanic lets tests see a recovered walker panic.
var onPanic func(any)

// Parse reads cmd as Bash run in cwd by a user whose home is home. A command
// Bash cannot parse only because of zsh glob qualifiers is read as
// zshGlobQualified describes.
func Parse(cmd, cwd, home string) (p Parsed) {
	if len(cmd) > MaxCommandLen {
		return Parsed{Unavailable: true, Reason: ReasonTooLong}
	}
	defer func() {
		// A defect in the walker must read as "could not tell", never as a
		// crash of the hook or a pass.
		if r := recover(); r != nil {
			if onPanic != nil {
				onPanic(r)
			}
			p = Parsed{Unavailable: true, Reason: ReasonParseFailure}
		}
	}()
	p = parse(cmd, cwd, home)
	if p.Unavailable && p.Reason == ReasonParseFailure {
		if q, ok := zshGlobQualified(cmd, cwd, home); ok {
			return q
		}
	}
	return p
}

// pwdRead is a plain read of PWD. A command that names PWD in any other way
// may set it, so its value is then not known.
var pwdRead = regexp.MustCompile(`\$(?:PWD\b|\{PWD\})`)

// parse reads cmd as Bash; Parse recovers a walker defect.
func parse(cmd, cwd, home string) Parsed {
	w := &walker{home: home, tmp: os.Getenv("TMPDIR")}
	st := &state{cwd: cwd, cwdKnown: cwd != "", plain: true}
	names := shellQuoting.Replace(cmd)
	w.loaderNamed = interpreterVar.MatchString(names)
	if filepath.IsAbs(cwd) && !strings.Contains(pwdRead.ReplaceAllLiteralString(names, ""), "PWD") {
		// The shell starts with PWD as its folder. It is known until the
		// folder may change, like any other variable the script sets.
		st.locals = map[string]string{"PWD": filepath.ToSlash(cwd)}
	}
	w.script(cmd, st, 0)
	return w.result()
}

type state struct {
	cwd      string
	cwdKnown bool
	wrappers []string
	depth    int
	// src is the script being walked, which the syntax tree's offsets are in.
	src    string
	locals map[string]string
	// A command with unknown shell-wide effects may change variable
	// attributes or install hooks. Later assignments are then uncertain too.
	localsOpaque bool
	// carried are the locals whose value was kept past a command that only
	// might have changed it; carryAll marks every later one too. They place
	// files and directories, but never name the program a call runs: a
	// program found that way is still treated as unread.
	carried  map[string]bool
	carryAll bool
	// captured is set while the walk is inside a construct whose output
	// goes somewhere its calls' own words do not say (Call.Captured).
	captured bool
	// repeats is set while the walk is inside a loop or a function (Call.Repeats).
	repeats bool
	// plain is set while the walk is in a plain sequence (Call.Ran), and guarded
	// after an && whose left side may fail. chain is Call.Chain.
	plain, guarded bool
	chain          []int
	pipes          []int // Call.Pipes
	// background is set for what the shell does not wait for.
	background bool
	// inChain is set for the left side of an && that is in a chain already.
	inChain bool
	// vars are the variables a wrapper that runs the script being walked
	// gave it (NAME=v sh -c '...'): every call of the script has them.
	vars []VarAssign
	// loop are the variables of the enclosing for loops whose every pass
	// reads them as one of their words (loopWords). Shared between copies:
	// never changed in place.
	loop map[string][]string
	// mutable is set while walking a script that can change shell state out
	// of sight of the walk (mayMutateShell): a function, trap or
	// declaration may then reassign a loop variable.
	mutable bool
	// notZsh is set while walking a script that a shell other than zsh runs
	// (bash -c, sh <<, env -S's words): its words never take zsh's =name
	// expansion (zshEquals). The command line itself may: it runs in the
	// user's shell, which may be zsh.
	notZsh bool
}

func (s *state) copy() *state {
	c := *s
	c.wrappers = slices.Clone(s.wrappers)
	c.vars = slices.Clone(s.vars)
	c.locals = maps.Clone(s.locals)
	return &c
}

func (s *state) with(wrappers ...string) *state {
	c := s.copy()
	c.wrappers = append(c.wrappers, wrappers...)
	return c
}

type walker struct {
	// mutating and succeeding keep the answers of mutates and succeeds.
	mutating, succeeding map[*syntax.Stmt]bool
	// aborting are the statements with a ${X:?}, which ends the shell when X is not
	// set. mutates finds them.
	aborting   map[*syntax.Stmt]bool
	background bool
	home       string
	// tmp is the environment's TMPDIR ("" when unset): what $TMPDIR in a
	// mktemp template, and a bare mktemp, resolve to while the script has
	// not set it. inMktemp is set while a mktemp's words are read.
	tmp      string
	inMktemp bool
	calls    []*Call
	assigned []string
	failed   bool
	reason   string
	// homes are the home variables' values the shell itself is given.
	homes []HomeAssign
	// vars are the bare assignments and declarations of any variable.
	vars []VarAssign
	// homeEdits is set by a construct that changes a variable the model does
	// not read (see Parsed.HomeEdits).
	homeEdits bool
	// unreadAssign: see Parsed.UnreadAssign.
	unreadAssign bool
	// loaderNamed is set when the text names a variable that may change what
	// an interpreter loads.
	loaderNamed bool
	// declarations: see Parsed.Declarations.
	declarations []Declaration
	// unsure is set by what may keep the rest of the command from running.
	unsure bool
	// chains and pipes count the numbers given out for Call.Chain and Call.Pipes.
	chains, pipes int
	// nested is set by any construct that makes the command not Flat.
	nested  bool
	visited map[*syntax.CallExpr]bool
}

func (w *walker) fail(reason string) {
	if !w.failed {
		w.failed, w.reason = true, reason
	}
}

func (w *walker) result() Parsed {
	out := Parsed{Unavailable: w.failed, Reason: w.reason, Assigned: w.assigned, Homes: w.homes, Vars: w.vars, HomeEdits: w.homeEdits, UnreadAssign: w.unreadAssign, Declarations: w.declarations, Flat: !w.failed && !w.nested, Background: w.background}
	if len(w.calls) == 0 {
		return out
	}
	out.Calls = make([]Call, len(w.calls))
	idx := make(map[*Call]int, len(w.calls))
	for i, c := range w.calls {
		idx[c] = i
	}
	loaderSet := w.loaderNamed || slices.ContainsFunc(w.assigned, changesInterpreter)
	for i, c := range w.calls {
		out.Calls[i] = *c
		out.Calls[i].PipeFrom = nil
		out.Calls[i].loaderSet = c.loaderSet || loaderSet
	}
	for i, c := range w.calls {
		if c.PipeFrom != nil {
			if j, ok := idx[c.PipeFrom]; ok {
				out.Calls[i].PipeFrom = &out.Calls[j]
			}
		}
	}
	return out
}

// parseSyntax parses src in the grammar of lang, each comment ended at its
// newline (shellcomment.End).
func parseSyntax(src string, lang syntax.LangVariant) (*syntax.File, error) {
	f, _, err := parseScript(src, lang)
	return f, err
}

// parseScript is parseSyntax with the text that the file's offsets are in.
func parseScript(src string, lang syntax.LangVariant) (*syntax.File, string, error) {
	src, err := shellcomment.End(src, func(text string) (*syntax.File, error) {
		return syntax.NewParser(syntax.Variant(lang), syntax.KeepComments(true)).Parse(strings.NewReader(text), "")
	})
	if err != nil {
		return nil, src, err
	}
	f, err := syntax.NewParser(syntax.Variant(lang)).Parse(strings.NewReader(src), "")
	return f, src, err
}

// script parses src and walks it. Every CallExpr in the tree must be reached
// by the walk; one that is not makes the parse unavailable rather than
// silently unread.
func (w *walker) script(src string, st *state, depth int) (head, tail *Call) {
	if depth > maxDepth {
		w.fail(ReasonTooDeep)
		return nil, nil
	}
	f, src, err := parseScript(src, syntax.LangBash)
	if err != nil {
		w.fail(ReasonParseFailure)
		return nil, nil
	}
	if w.visited == nil {
		w.visited = map[*syntax.CallExpr]bool{}
	}
	if depth > 0 {
		w.nested = true
	}
	st = st.copy()
	st.depth, st.src = depth, src
	if depth > 0 {
		defer w.keepUnsure()()
		st.plain = false
	}
	if depth > 0 {
		// An explicit shell or wrapper has its own environment. The model
		// does not infer which caller bindings it inherits.
		st.locals = nil
		st.loop = nil
	}
	st.mutable = st.mutable || mayMutateShell(f)
	if runsHiddenCode(f, !st.notZsh, depth == 0) {
		w.fail(ReasonCodeExpansion)
	}
	head, tail = w.stmts(f.Stmts, st)
	if depth == 0 && !w.failed {
		w.exportedDirectory(f.Stmts)
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.CallExpr:
			if !w.visited[x] {
				w.fail(ReasonUnvisited)
			}
		case *syntax.BinaryCmd:
		case *syntax.Stmt:
			if x.Background || x.Coprocess {
				w.nested, w.background = true, true
			}
		case *syntax.WordIter:
			// for NAME in ...: the loop assigns NAME on every pass.
			w.homeEdits = true
		case *syntax.ParamExp:
			if x.Exp != nil && (x.Exp.Op == syntax.AssignUnset || x.Exp.Op == syntax.AssignUnsetOrNull) {
				w.homeEdits = true
				if x.Param != nil && zshEquals(x.Exp.Word, st) {
					// zsh gives the name the path ${x:==name} stands
					// for, as it does for x==name.
					w.vars = append(w.vars, VarAssign{Name: x.Param.Value, Value: printWord(x.Exp.Word)})
				}
			}
		case *syntax.BinaryArithm:
			if arithAssigns(x.Op) {
				w.homeEdits = true
			}
		case *syntax.UnaryArithm:
			if x.Op == syntax.Inc || x.Op == syntax.Dec {
				w.homeEdits = true
			}
		case *syntax.DeclClause:
			w.nested = true // a declaration builtin is not a simple command
			for _, a := range x.Args {
				if a.Name == nil && a.Value != nil && len(a.Value.Parts) == 1 {
					if l, ok := a.Value.Parts[0].(*syntax.Lit); ok && strings.HasPrefix(l.Value, "-") && strings.Contains(l.Value, "n") {
						w.homeEdits = true // declare -n: a name reference
					}
				}
				if a.Name == nil && a.Value != nil && !strings.HasPrefix(printWord(a.Value), "-") {
					w.unreadAssign = true
				}
			}
		case syntax.Command, *syntax.CmdSubst, *syntax.ProcSubst:
			w.nested = true
		}
		return true
	})
	return head, tail
}

func (w *walker) stmts(list []*syntax.Stmt, st *state) (head, tail *Call) {
	for _, s := range list {
		h, t := w.stmt(s, st)
		if head == nil {
			head = h
		}
		if t != nil {
			tail = t
		}
	}
	return head, tail
}

// maxNested bounds the numbers that one call keeps in Call.Chain and Call.Pipes.
const maxNested = 64

// group walks ( … ) or { … }, which succeeds when its last command does.
func (w *walker) group(list []*syntax.Stmt, st *state, inChain bool) (head, tail *Call) {
	last := max(len(list)-1, 0)
	head, tail = w.stmts(list[:last], st)
	st.inChain = inChain
	h, t := w.stmts(list[last:], st)
	st.inChain = false
	return first(head, h), first(t, tail)
}

func (w *walker) stmt(s *syntax.Stmt, st *state) (head, tail *Call) {
	if s == nil {
		return nil, nil
	}
	if s.Background || s.Coprocess {
		st = st.copy()
		st.plain, st.background = false, true // it may not have run yet when the next command does
	}
	if w.mutates(s) {
		st.locals = nil
	}
	switch s.Cmd.(type) {
	case *syntax.BinaryCmd, *syntax.Subshell, *syntax.Block, *syntax.TimeClause:
		w.unsure = w.unsure || len(s.Redirs) > 0 && w.aborting[s]
	default:
		w.unsure = w.unsure || w.aborting[s]
	}
	var redirectState *state
	if _, simple := s.Cmd.(*syntax.CallExpr); !simple && len(s.Redirs) > 0 {
		redirectState = st.copy()
		// The compound's redirects take its calls' output.
		if !st.captured {
			st.captured = true
			defer func() { st.captured = false }()
		}
	}
	inChain := st.inChain && !s.Negated
	st.inChain = false
	switch s.Cmd.(type) {
	case *syntax.TestClause, *syntax.ArithmCmd, *syntax.LetClause:
	case nil, *syntax.CallExpr, *syntax.BinaryCmd, *syntax.Subshell, *syntax.Block, *syntax.TimeClause, *syntax.DeclClause:
	default:
		// A branch, a loop or a function: its calls may not run, and may end the
		// shell.
		plain := st.plain
		st.plain, w.unsure = false, true
		defer func(st *state) { st.plain = plain }(st)
	}
	switch cmd := s.Cmd.(type) {
	case nil:
		if len(s.Redirs) > 0 {
			c := w.compoundRedirects(s.Redirs, st)
			return c, c
		}
		return nil, nil
	case *syntax.CallExpr:
		c := w.callExpr(cmd, withZshClobbers(cmd.Args, s.Redirs, st), st)
		return c, c
	case *syntax.BinaryCmd:
		if cmd.Op == syntax.Pipe || cmd.Op == syntax.PipeAll {
			sx, sy := st.copy(), st.copy()
			if w.pipes++; len(st.pipes) < maxNested {
				sx.pipes, sy.pipes = append(slices.Clip(st.pipes), 2*w.pipes), append(slices.Clip(st.pipes), 2*w.pipes+1)
			} else {
				sx.plain, sy.plain = false, false
			}
			if _, simple := cmd.X.Cmd.(*syntax.CallExpr); !simple {
				// Every call of a piped compound writes into the pipe, not
				// only the one PipeFrom names.
				sx.captured = true
			}
			hx, tx := w.stmt(cmd.X, sx)
			before := len(w.calls)
			hy, ty := w.stmt(cmd.Y, sy)
			if hy != nil && tx != nil && hy.PipeFrom == nil {
				hy.PipeFrom = tx
			}
			if _, simple := cmd.Y.Cmd.(*syntax.CallExpr); !simple && tx != nil {
				// Any call of a compound may read the pipe it is fed.
				for _, c := range w.calls[before:] {
					if c.PipeFrom == nil {
						c.PipeFrom = tx
					}
				}
			}
			head, tail = first(hx, hy), first(ty, tx)
			// Bash's lastpipe option and zsh run the last component here.
			if plainProgram(cmd.Y) {
				st.carry()
			} else {
				st.locals = nil
			}
		} else {
			plain, guarded, chain := st.plain, st.guarded, st.chain
			if cmd.Op == syntax.AndStmt {
				if !inChain {
					w.chains++
					if len(st.chain) == maxNested {
						st.chain = nil
					}
					st.chain = append(slices.Clip(st.chain), w.chains)
				}
				st.inChain = !cmd.X.Negated
			}
			hx, tx := w.stmt(cmd.X, st)
			left := st.copy()
			if cmd.Op != syntax.AndStmt {
				st.locals = nil
			}
			st.plain = plain && cmd.Op == syntax.AndStmt
			st.guarded = guarded || !w.succeeds(cmd.X)
			hy, ty := w.stmt(cmd.Y, st)
			st.plain, st.guarded, st.chain = plain, guarded, chain
			head, tail = first(hx, hy), first(ty, tx)
			st.localsOpaque = st.localsOpaque || left.localsOpaque
			if cmd.Op == syntax.OrStmt && endsInExit(cmd.Y) {
				// What follows runs only when the left side succeeded.
				st.locals = left.locals
				st.carry()
			}
			for name, value := range st.locals {
				if prior, ok := left.locals[name]; !ok || prior != value {
					delete(st.locals, name)
				}
			}
		}
	case *syntax.Subshell:
		head, tail = w.group(cmd.Stmts, st.copy(), inChain)
	case *syntax.Block:
		head, tail = w.group(cmd.Stmts, st, inChain)
	case *syntax.IfClause:
		for ic := cmd; ic != nil; ic = ic.Else {
			st.locals = nil
			h1, t1 := w.stmts(ic.Cond, st)
			h2, t2 := w.stmts(ic.Then, st)
			head, tail = first(head, h1, h2), first(t2, t1, tail)
		}
		st.locals = nil
	case *syntax.WhileClause:
		opaque := st.localsOpaque
		st.locals = nil
		st.localsOpaque = true
		repeats := st.repeats
		st.repeats = true
		h1, t1 := w.stmts(cmd.Cond, st)
		h2, t2 := w.stmts(cmd.Do, st)
		st.repeats = repeats
		head, tail = first(h1, h2), first(t2, t1)
		st.localsOpaque = opaque || mayMutateShell(cmd)
	case *syntax.ForClause:
		opaque := st.localsOpaque
		st.locals = nil
		st.localsOpaque = true
		w.substitutionsIn(cmd.Loop, st)
		outer := st.loop
		if name, words, ok := loopWords(cmd, st.mutable, st.notZsh); ok {
			st.loop = withLoop(outer, name, words)
		}
		w.zshLoopValues(cmd, st)
		repeats := st.repeats
		st.repeats = true
		head, tail = w.stmts(cmd.Do, st)
		st.repeats = repeats
		st.loop = outer
		st.localsOpaque = opaque || mayMutateShell(cmd)
	case *syntax.CaseClause:
		w.wordValue(cmd.Word, st)
		for _, item := range cmd.Items {
			st.locals = nil
			for _, p := range item.Patterns {
				w.wordValue(p, st)
			}
			h, t := w.stmts(item.Stmts, st)
			head, tail = first(head, h), first(t, tail)
		}
		st.locals = nil
	case *syntax.FuncDecl:
		sub := st.copy()
		sub.locals = nil
		// Where a function's output goes is decided where it is called.
		sub.captured = true
		sub.repeats = true
		head, tail = w.stmt(cmd.Body, sub)
		// Calls can now execute a function in this shell.
		st.forgetLocals()
	case *syntax.TimeClause:
		// time runs its command in this shell: a cd there stays.
		timed := st.with("time")
		head, tail = w.stmt(cmd.Stmt, timed)
		timed.wrappers = st.wrappers
		*st = *timed
	case *syntax.CoprocClause:
		sub := st.copy()
		sub.background = true
		head, tail = w.stmt(cmd.Stmt, sub)
	case *syntax.DeclClause:
		w.declare(cmd, st)
		for _, a := range cmd.Args {
			if a.Name == nil {
				continue
			}
			v := VarAssign{Name: a.Name.Value}
			switch {
			case zshEquals(a.Value, st):
				// zsh replaces the value of export x==name with a
				// command's path, as it does a bare x==name.
				v.Value = printWord(a.Value)
			case a.Value != nil:
				v.Value, v.Literal = w.mktempWord(a.Value, st)
			case a.Naked:
				v.Value, v.Literal = st.locals[a.Name.Value]
			default:
				v.Literal = true // NAME= is the empty string
			}
			w.vars = append(w.vars, v)
		}
		// A home variable's value is read before the declaration makes
		// every later binding uncertain.
		for _, a := range cmd.Args {
			if a.Name == nil || !slices.Contains(HomeVars, a.Name.Value) {
				continue
			}
			h := HomeAssign{Name: a.Name.Value, Exported: cmd.Variant.Value == "export" || a.Name.Value == "HOME", At: len(w.calls)}
			if a.Value != nil {
				h.Value, h.Literal = w.homeValue(a.Value, st)
			} else {
				h.Value, h.Literal = st.locals[a.Name.Value]
			}
			w.homes = append(w.homes, h)
		}
		st.forgetLocals()
		for _, a := range cmd.Args {
			if a.Name != nil {
				w.assign(a.Name.Value)
			} else if a.Value != nil {
				// A quoted or escaped argument: export 'NAME'=v.
				if v, lit, _ := w.wordValue(a.Value, st); lit && !strings.HasPrefix(v, "-") {
					name, _, _ := strings.Cut(v, "=")
					w.assign(name)
				}
			}
		}
		w.substitutionsIn(cmd, st)
	default:
		// TestClause, ArithmCmd, LetClause, …: no command of their own, but a
		// substitution inside one still runs.
		w.substitutionsIn(cmd, st)
		st.locals = nil
	}
	if _, isCall := s.Cmd.(*syntax.CallExpr); !isCall && s.Cmd != nil && len(s.Redirs) > 0 {
		c := w.compoundRedirects(s.Redirs, redirectState)
		tail = first(tail, c)
	}
	return head, tail
}

// plainProgram reports a statement that is one literal program and not a
// shell builtin, so that it cannot change this shell's variables.
func plainProgram(s *syntax.Stmt) bool {
	c, ok := s.Cmd.(*syntax.CallExpr)
	if !ok || len(c.Assigns) != 0 || len(c.Args) == 0 || mutatingExpansion(s) {
		return false
	}
	// A backslash or a zsh precommand word (noglob read) hides a builtin.
	name := c.Args[0].Lit()
	return name != "" && name != "-" && name != "cd" && !strings.Contains(name, `\`) &&
		!precommandWords[name] && !statefulBuiltin(name)
}

// text is what the script being walked says from one place to another.
func (s *state) text(from, to syntax.Pos) string {
	if from, to := from.Offset(), to.Offset(); from < to && to <= uint(len(s.src)) {
		return s.src[from:to]
	}
	return ""
}

// declare records a command that is no Call.
func (w *walker) declare(n syntax.Node, st *state) {
	if text := st.text(n.Pos(), n.End()); text != "" {
		w.declarations = append(w.declarations, Declaration{At: len(w.calls), Spellings: []string{text}, Ran: w.ran(st), Chain: w.chain(st), Pipes: st.pipes, Reorders: st.reorders()})
	}
}

// reorders is Call.Reorders for a call walked now.
func (s *state) reorders() bool { return s.repeats || s.background }

// ran is Call.Ran for a call walked now.
func (w *walker) ran(st *state) bool { return st.plain && !st.guarded && !w.unsure }

// chain is Call.Chain for a call walked now.
func (w *walker) chain(st *state) []int {
	if st.plain && !w.unsure {
		return st.chain
	}
	return nil
}

// mutates is mutatingExpansion, which reads each part of a nested command once.
func (w *walker) mutates(s *syntax.Stmt) bool {
	if got, known := w.mutating[s]; known {
		return got
	}
	if w.mutating == nil {
		w.mutating, w.aborting = map[*syntax.Stmt]bool{}, map[*syntax.Stmt]bool{}
	}
	var open []syntax.Node
	mark := func(in map[*syntax.Stmt]bool) {
		for _, n := range slices.Backward(open) {
			if s, is := n.(*syntax.Stmt); is {
				if in[s] {
					break // and so are those around it
				}
				in[s] = true
			}
		}
	}
	syntax.Walk(s, func(n syntax.Node) bool {
		if n == nil {
			open = open[:len(open)-1]
			return true
		}
		open = append(open, n)
		if in, is := n.(*syntax.Stmt); is {
			w.mutating[in] = false
		}
		if mutatingNode(n) {
			mark(w.mutating)
		}
		if p, is := n.(*syntax.ParamExp); is && p.Exp != nil && (p.Exp.Op == syntax.ErrorUnset || p.Exp.Op == syntax.ErrorUnsetOrNull) {
			mark(w.aborting)
		}
		return true
	})
	return w.mutating[s]
}

// succeeds reports a command taken to succeed: one that only prepares the next.
func (w *walker) succeeds(s *syntax.Stmt) (ok bool) {
	if got, known := w.succeeding[s]; known {
		return got
	}
	defer func() {
		if w.succeeding == nil {
			w.succeeding = map[*syntax.Stmt]bool{}
		}
		w.succeeding[s] = ok
	}()
	if s.Negated || len(s.Redirs) > 0 {
		return false
	}
	switch cmd := s.Cmd.(type) {
	case *syntax.BinaryCmd:
		return cmd.Op == syntax.AndStmt && w.succeeds(cmd.X) && w.succeeds(cmd.Y)
	case *syntax.DeclClause:
		// declare -F name fails when there is no such function.
		return cmd.Variant.Value != "local" && !slices.ContainsFunc(cmd.Args, func(a *syntax.Assign) bool {
			return a.Name == nil && (a.Value == nil || a.Value.Lit() == "" || strings.ContainsAny(a.Value.Lit(), "fFp"))
		})
	case *syntax.CallExpr:
		if len(cmd.Args) > 1 && cmd.Args[0].Lit() == "mkdir" {
			return cmd.Args[1].Lit() == "-p"
		}
		if len(cmd.Args) == 0 {
			substitutes := false // X=$(make gen) fails when make does
			syntax.Walk(cmd, func(n syntax.Node) bool {
				_, is := n.(*syntax.CmdSubst)
				substitutes = substitutes || is
				return !substitutes
			})
			return !substitutes
		}
		return slices.Contains([]string{"cd", "pushd", "echo", "printf", "true", ":", "pwd"}, cmd.Args[0].Lit())
	}
	return false
}

// endings are the programs after which the rest of the command may not run, or
// which change what runs.
var endings = strings.Fields("exit return break continue exec kill false logout bye set shopt trap alias eval source . enable")

// harmlessOptions are zsh's options after which every command still runs.
var harmlessOptions = strings.Fields("match nomatch nullglob cshnullglob extendedglob globdots dotglob globstarshort globsubst numericglobsort bareglobqual caseglob casematch kshglob shglob badpattern shwordsplit ksharrays kshtypeset interactivecomments rcquotes rcexpandparam pipefail localoptions localtraps localpatterns autocd autopushd pushdsilent pushdignoredups multios beep notify histignoredups histignorealldups histignorespace sharehistory appendhistory incappendhistory banghist promptsubst warncreateglobal")

// mayStop reports zsh's setopt, unsetopt or emulate with a word that may end the
// shell or skip commands.
func mayStop(name string, ws *words, i int) bool {
	if name != "setopt" && name != "unsetopt" && name != "emulate" {
		return false
	}
	for ; i < ws.len(); i++ {
		word := strings.ToLower(strings.ReplaceAll(ws.val[i], "_", ""))
		emulates := name == "emulate" && slices.Contains([]string{"-l", "-r", "-lr", "zsh", "sh", "ksh", "bash"}, word)
		if !ws.lit[i] || !emulates && word != "-o" && !slices.Contains(harmlessOptions, strings.TrimPrefix(word, "no")) &&
			!slices.Contains(harmlessOptions, word) {
			return true
		}
	}
	return false
}

// keepUnsure returns a func to call after what runs in a shell of its own.
func (w *walker) keepUnsure() func() {
	unsure := w.unsure
	return func() { w.unsure = unsure }
}

// endsInExit reports a statement that always leaves the shell: exit, or a
// block whose last command is exit.
func endsInExit(s *syntax.Stmt) bool {
	if s.Background || s.Coprocess || s.Negated {
		return false
	}
	switch cmd := s.Cmd.(type) {
	case *syntax.CallExpr:
		return len(cmd.Assigns) == 0 && len(cmd.Args) > 0 && cmd.Args[0].Lit() == "exit"
	case *syntax.Block:
		return len(cmd.Stmts) > 0 && endsInExit(cmd.Stmts[len(cmd.Stmts)-1])
	}
	return false
}

// assign records a variable name the command sets.
func (w *walker) assign(name string) {
	if name != "" {
		w.assigned = append(w.assigned, name)
	}
}

func first(cs ...*Call) *Call {
	for _, c := range cs {
		if c != nil {
			return c
		}
	}
	return nil
}

// substitutionsIn walks every command substitution and process substitution
// under n, and nothing else.
func (w *walker) substitutionsIn(n syntax.Node, st *state) []string {
	if n == nil {
		return nil
	}
	var names []string
	syntax.Walk(n, func(node syntax.Node) bool {
		var list []*syntax.Stmt
		switch x := node.(type) {
		case *syntax.CmdSubst:
			list = x.Stmts
		case *syntax.ProcSubst:
			list = x.Stmts
		default:
			return true
		}
		before := len(w.calls)
		sub := st.copy()
		sub.captured, sub.plain = true, false
		keep := w.keepUnsure()
		w.stmts(list, sub)
		keep()
		for _, c := range w.calls[before:] {
			names = append(names, c.Name)
		}
		return false
	})
	return names
}

// compoundRedirects records the redirections of a statement whose command is
// not a simple call ({ …; } > f, while … done > f) as a call with no argv.
func (w *walker) compoundRedirects(redirs []*syntax.Redirect, st *state) *Call {
	c := &Call{Cwd: st.cwdIf(), Literal: true, Wrappers: slices.Clone(st.wrappers)}
	w.redirects(c, redirs, st)
	w.calls = append(w.calls, c)
	return c
}

func (s *state) cwdIf() string {
	if !s.cwdKnown {
		return ""
	}
	return s.cwd
}

// leadingTabs are what <<- removes from a here-document.
var leadingTabs = regexp.MustCompile(`(?m)^\t+`)

// literalParts is a here-document's text with a NUL for each expansion.
func literalParts(word *syntax.Word, mode wordMode) string {
	var b strings.Builder
	for _, part := range word.Parts {
		if lit, is := part.(*syntax.Lit); is {
			if text := lit.Value; mode == heredocBody {
				b.WriteString(unescapeHeredoc(text))
			} else {
				b.WriteString(text)
			}
		} else {
			b.WriteByte(0)
		}
	}
	return b.String()
}

func (w *walker) redirects(c *Call, redirs []*syntax.Redirect, st *state) {
	for _, r := range redirs {
		rd := Redirect{Op: r.Op.String()}
		if r.N != nil {
			rd.Fd = r.N.Value
		}
		if r.Word != nil {
			mode := ordinaryWord
			if writeRedirect(rd) && (c.Cwd == st.cwdIf()) {
				mode = redirectWord
			}
			// A redirect that brace-expands to more than one word is an
			// error the shell reports; one alternative is the word itself.
			word := r.Word
			alts, ok := braceWords(word)
			if ok && len(alts) == 1 {
				word = alts[0]
			}
			v, lit, _, at := w.wordValueGlob(word, st, mode)
			if !ok || len(alts) != 1 {
				v, lit = printWord(r.Word), false
			}
			rd.Target, rd.Literal = v, lit
			if lit && at >= 0 {
				rd.Glob, rd.GlobDir = true, globDir(v, at)
			}
			if !lit && ok && len(alts) == 1 && writeRedirect(rd) && len(st.loop) > 0 {
				rd.LoopTargets = w.loopTargets(word, st, mode)
			}
		}
		if r.Hdoc != nil {
			text := ""
			c.HeredocStart, c.HeredocEnd = 0, 0
			if st.depth == 0 && r.Hdoc.Pos().IsValid() && r.Hdoc.End().IsValid() {
				c.HeredocStart, c.HeredocEnd = int(r.Hdoc.Pos().Offset()), int(r.Hdoc.End().Offset())
			}
			v, lit, _ := w.wordValueMode(r.Hdoc, st, heredocMode(r))
			if lit {
				c.Heredoc, text = v, v
			} else {
				c.Heredoc, text = "", literalParts(r.Hdoc, heredocMode(r))
				rd.Literal = false
			}
			if rd.Op == "<<-" {
				text = leadingTabs.ReplaceAllString(text, "")
			}
			c.HeredocTexts = append(c.HeredocTexts, text)
			rd.Target = ""
		}
		c.Redirects = append(c.Redirects, rd)
	}
}

// maxBraceWords bounds the words one brace expansion may produce: a word that
// would expand to more is non-literal.
const maxBraceWords = 64

// braceWords is word after brace expansion: the word itself when it holds
// none, else each word it expands to, in the shell's order, with an
// unquoted empty one dropped as the shell drops it. ok is false past
// maxBraceWords. A word with a command or process substitution is not
// expanded: it is non-literal whatever its braces, and its substitution is
// walked once.
func braceWords(word *syntax.Word) (alts []*syntax.Word, ok bool) {
	substitutes := false
	syntax.Walk(word, func(n syntax.Node) bool {
		switch n.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			substitutes = true
		}
		return !substitutes
	})
	cp := *word // SplitBraces rewrites the word it is given; the tree keeps its own
	if substitutes || !syntax.SplitBraces(&cp) {
		return []*syntax.Word{word}, true
	}
	for alt, err := range expand.BracesSeq(nil, &cp) {
		if err != nil || len(alts) == maxBraceWords {
			return nil, false
		}
		if !slices.ContainsFunc(alt.Parts, func(p syntax.WordPart) bool {
			l, isLit := p.(*syntax.Lit)
			return !isLit || l.Value != ""
		}) {
			continue
		}
		alts = append(alts, alt)
	}
	return alts, true
}

// argWords evaluates one argument word into the words the shell makes of
// it: one per brace alternative, each with the directory of its matches
// when it is a glob ("" and false otherwise).
func (w *walker) argWords(word *syntax.Word, st *state) (vals []string, lits []bool, subs [][]string, globs []*string) {
	alts, ok := braceWords(word)
	if !ok {
		_, _, s := w.wordValue(word, st)
		return []string{printWord(word)}, []bool{false}, [][]string{s}, []*string{nil}
	}
	for _, alt := range alts {
		v, lit, s, at := w.wordValueGlob(alt, st, ordinaryWord)
		var g *string
		if lit && at >= 0 {
			d := globDir(v, at)
			g = &d
		}
		vals, lits, subs, globs = append(vals, v), append(lits, lit), append(subs, s), append(globs, g)
	}
	return vals, lits, subs, globs
}

// wordValue evaluates w as far as it is literal: quotes removed, escapes
// applied, a leading ~ and $HOME expanded. lit is false when any part depends
// on the environment or another command; subs names the commands that run
// inside substitutions in the word (they are walked as calls of their own).
func (w *walker) wordValue(word *syntax.Word, st *state) (val string, lit bool, subs []string) {
	return w.wordValueMode(word, st, ordinaryWord)
}

type wordMode uint8

const (
	ordinaryWord wordMode = iota
	assignmentWord
	redirectWord
	// heredocBody is a here-document the shell expands, quotedHeredocBody
	// one it passes on as written because its delimiter is quoted (<<'EOF').
	heredocBody
	quotedHeredocBody
)

// heredocMode is how the shell reads the body of the here-document r.
func heredocMode(r *syntax.Redirect) wordMode {
	for _, part := range r.Word.Parts {
		if l, ok := part.(*syntax.Lit); !ok || strings.Contains(l.Value, `\`) {
			return quotedHeredocBody
		}
	}
	return heredocBody
}

func (w *walker) wordValueMode(word *syntax.Word, st *state, mode wordMode) (val string, lit bool, subs []string) {
	val, lit, subs, _ = w.wordValueGlob(word, st, mode)
	return val, lit, subs
}

// wordValueGlob is wordValueMode that also reports, for a literal word, the
// offset in val of its first unquoted glob metacharacter, or -1.
func (w *walker) wordValueGlob(word *syntax.Word, st *state, mode wordMode) (val string, lit bool, subs []string, globAt int) {
	globAt = -1
	if word == nil {
		return "", true, nil, globAt
	}
	var b strings.Builder
	// A word zsh replaces with a command's path is not the text it spells,
	// nor is an assignment's value with an =name after a : (x=a:=name).
	heredoc := mode == heredocBody || mode == quotedHeredocBody
	lit = heredoc || !zshEquals(word, st) && (mode != assignmentWord || !zshColonEquals(word, st))
	resolvedLocal, glob, tilde := false, false, false
	for i, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			v := p.Value
			if heredoc {
				// No quoting, tilde or glob in a here-document.
				if mode == heredocBody {
					v = unescapeHeredoc(v)
				}
				b.WriteString(v)
				break
			}
			glob = glob || strings.ContainsAny(v, "*?[{}")
			if i == 0 {
				tilde = strings.HasPrefix(v, "~")
				if tilde && mode == assignmentWord {
					// Tilde expansion depends on the shell's actual HOME or
					// directory stack rather than an ordinary value binding.
					lit = false
				} else if exp, ok := w.tilde(v); ok {
					v = exp
				} else if strings.HasPrefix(v, "~") {
					lit = false
				} else if m := assignedTilde.FindStringSubmatch(v); m != nil {
					if exp, ok := w.tilde(m[2]); ok {
						v = m[1] + exp
					}
				}
			}
			if off, ok := globOffset(v); ok && globAt < 0 && mode != assignmentWord {
				globAt = b.Len() + off
			}
			b.WriteString(unescapeUnquoted(v))
		case *syntax.SglQuoted:
			if p.Dollar {
				v, ok := ansiC(p.Value)
				if !ok {
					lit = false
				}
				b.WriteString(v)
			} else {
				b.WriteString(p.Value)
			}
		case *syntax.DblQuoted:
			for _, dp := range p.Parts {
				switch q := dp.(type) {
				case *syntax.Lit:
					b.WriteString(unescapeDouble(q.Value))
				case *syntax.ParamExp:
					if v, ok, local := w.param(q, st, mode, true); ok {
						b.WriteString(v)
						resolvedLocal = resolvedLocal || local
					} else {
						lit = false
						subs = append(subs, w.substitutionsIn(q, st)...)
					}
				default:
					lit = false
					subs = append(subs, w.substitutionsIn(dp, st)...)
				}
			}
		case *syntax.ParamExp:
			if v, ok, local := w.param(p, st, mode, heredoc); ok {
				b.WriteString(v)
				resolvedLocal = resolvedLocal || local
			} else {
				lit = false
				subs = append(subs, w.substitutionsIn(p, st)...)
			}
		default:
			lit = false
			subs = append(subs, w.substitutionsIn(part, st)...)
		}
		if b.Len() > MaxCommandLen {
			lit = false
		}
	}
	if mode == redirectWord && resolvedLocal && (glob || tilde) {
		lit = false
	}
	if !lit {
		return printWord(word), false, subs, -1
	}
	return b.String(), true, subs, globAt
}

// zshEquals reports a word zsh replaces with the path of a command when the
// script may run in zsh (state.notZsh): one that starts with an unquoted =
// and goes on (=git is the first git on PATH, so `rm =git` removes it).
// Bash and sh take the word as written.
func zshEquals(word *syntax.Word, st *state) bool {
	return (st == nil || !st.notZsh) && zshEqualsWord(word)
}

// zshColonEquals reports an assignment value, where the script may run in
// zsh, with an unquoted := in it: zsh reads an =name after each : of an
// assignment's value (x=a:=git is a:<path of git>).
func zshColonEquals(word *syntax.Word, st *state) bool {
	if st != nil && st.notZsh {
		return false
	}
	return slices.ContainsFunc(word.Parts, func(p syntax.WordPart) bool {
		l, ok := p.(*syntax.Lit)
		return ok && strings.Contains(l.Value, ":=")
	})
}

// zshEqualsWord reports a word that starts with an unquoted = and goes on.
func zshEqualsWord(word *syntax.Word) bool {
	if word == nil || len(word.Parts) == 0 {
		return false
	}
	l, ok := word.Parts[0].(*syntax.Lit)
	return ok && strings.HasPrefix(l.Value, "=") && (len(l.Value) > 1 || len(word.Parts) > 1)
}

// zshLoopValues records, as a value the loop variable may hold, each word of
// a for loop that zsh replaces with a command's path (zshEquals): the
// variable's value is that path, which a reader of Vars finds by reading the
// word again (WordPatterns). loopWords refuses such a loop.
func (w *walker) zshLoopValues(fc *syntax.ForClause, st *state) {
	it, ok := fc.Loop.(*syntax.WordIter)
	if !ok || it.Name == nil {
		return
	}
	for _, item := range it.Items {
		if zshEquals(item, st) {
			w.vars = append(w.vars, VarAssign{Name: it.Name.Value, Value: printWord(item)})
		}
	}
}

// globOffset is the offset, in raw's unescaped text, of its first unescaped
// glob metacharacter: * or ?, or a [ that a ] closes later in raw.
func globOffset(raw string) (int, bool) {
	out := 0
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '\\':
			if i+1 < len(raw) {
				i++
				if raw[i] != '\n' {
					out++
				}
				continue
			}
		case '*', '?':
			return out, true
		case '[':
			if strings.Contains(raw[i+1:], "]") {
				return out, true
			}
		}
		out++
	}
	return 0, false
}

// globDir is the directory the matches of the glob val lie in, at is the
// offset of its first metacharacter: the text before the segment holding it,
// with the segments after it applied, so a ".." climbs out of the wildcard
// (*/../../x lies in ..). A later segment with a metacharacter is a wildcard
// too. The result is as written: relative, or absolute after the tilde.
func globDir(val string, at int) string {
	start := strings.LastIndex(val[:at], "/") + 1
	segs := strings.Split(val[start:], "/")
	for k, s := range segs {
		if k == 0 || strings.ContainsAny(s, "*?[") {
			segs[k] = "\x00"
		}
	}
	joined := path.Clean(val[:start] + strings.Join(segs, "/"))
	wild := strings.Index(joined, "\x00")
	switch {
	case wild < 0:
		return joined
	case wild == 0:
		return "."
	case wild == 1 && joined[0] == '/':
		return "/"
	}
	return strings.TrimSuffix(joined[:wild], "/")
}

// assignedTilde is a word whose tilde follows its first =: bash expands it
// in an argument shaped like an assignment (of=~/x), and a long option's
// value (--output=~/x) is read the same way so a path is never taken as
// relative when it may be the home.
var assignedTilde = regexp.MustCompile(`^((?:[A-Za-z_][A-Za-z0-9_]*|--?[A-Za-z][A-Za-z0-9-]*)=)(~(?:/.*)?)$`)

// tilde expands a leading ~ to the home the command was parsed for, and a
// leading ~name to that user's home in the user database. ok is false when
// neither is known; ~+, ~- and a ~ followed by a digit (the directory
// stack) are never read.
func (w *walker) tilde(v string) (string, bool) {
	name, rest, slash := strings.Cut(strings.TrimPrefix(v, "~"), "/")
	if !strings.HasPrefix(v, "~") {
		return "", false
	}
	home := w.home
	if name != "" {
		if !userName.MatchString(name) {
			return "", false
		}
		h, ok := lookupHome(name)
		if !ok {
			return "", false
		}
		home = h
	}
	if home == "" {
		return "", false
	}
	if !slash {
		return home, true
	}
	return home + "/" + rest, true
}

// userName is a login name as bash reads one after a ~: not +, - or a
// directory-stack index.
var userName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.@-]*$`)

// lookupHome is a user's home directory from the user database. It is a
// variable so a test can stand in for the database.
var lookupHome = func(name string) (string, bool) {
	u, err := user.Lookup(name)
	if err != nil || u.HomeDir == "" {
		return "", false
	}
	return u.HomeDir, true
}

func (w *walker) param(p *syntax.ParamExp, st *state, mode wordMode, quoted bool) (string, bool, bool) {
	if p.Param == nil || p.Excl || p.Length || p.Width || p.IsSet || p.Index != nil || p.Slice != nil || p.Repl != nil || p.Names != 0 || len(p.Modifiers) > 0 || p.NestedParam != nil || p.Flags != nil {
		return "", false, false
	}
	name := p.Param.Value
	value, ok, local := w.paramValue(name, st, mode, quoted)
	if p.Exp != nil {
		// A trim of a known value by a literal pattern, or a default for
		// an unset TMPDIR, is still certain; any other expansion is not.
		return w.expand(p.Exp, name, value, ok, local, st, mode, quoted)
	}
	if ok && local {
		// Unquoted redirect operands are subject to field splitting and
		// globbing. Only resolve a simple non-empty word in that context.
		return value, quoted || mode == assignmentWord || simpleRedirectValue(value), true
	}
	return value, ok, local
}

// homeValue is the value a word gives a home variable: a mktemp result, or
// a word whose expansions are locals and the environment's temporary
// directory (homeTempVars), read as in a mktemp template.
func (w *walker) homeValue(word *syntax.Word, st *state) (string, bool) {
	if zshEquals(word, st) {
		return "", false
	}
	if v, ok := w.mktempValue(word, st); ok {
		return v, true
	}
	w.inMktemp = true
	defer func() { w.inMktemp = false }()
	v, ok := w.mktempWord(word, st)
	if !ok || v == "" {
		return "", false
	}
	return v, true
}

// homeTempVars are the environment's names for its temporary directory
// that a home variable's value may use: TMPDIR, and Windows's TEMP and TMP.
var homeTempVars = []string{"TMPDIR", "TEMP", "TMP"}

// paramValue is a parameter's value where it is certain: a local the
// script set (in a redirect, an assignment or a double-quoted argument),
// HOME, or TMPDIR in a mktemp template while the script has not set it.
func (w *walker) paramValue(name string, st *state, mode wordMode, quoted bool) (string, bool, bool) {
	// An argument resolves a local inside double quotes, where the shell
	// neither splits nor globs it, or unquoted when its value is one plain
	// word (no blank, glob or backslash) and the script has not changed
	// IFS: splitting and globbing then leave it as it is.
	if value, ok := st.locals[name]; ok && (mode != ordinaryWord || quoted || simpleRedirectValue(value) && !slices.Contains(w.assigned, "IFS")) {
		return value, true, true
	}
	if name == "HOME" && w.home != "" && mode != assignmentWord {
		return w.home, true, false
	}
	if name == "TMPDIR" && w.inMktemp && w.tmp != "" && !st.localsOpaque && !slices.Contains(w.assigned, name) {
		return w.tmp, true, false
	}
	if slices.Contains(homeTempVars[1:], name) && w.inMktemp && !st.localsOpaque && !slices.Contains(w.assigned, name) {
		if v := os.Getenv(name); v != "" {
			return v, true, false
		}
	}
	return "", false, false
}

// expand applies a ${name%pattern}, ${name#pattern} (and their long forms)
// or ${TMPDIR:-word} expansion when its result is certain: the pattern is
// literal with no glob, and a default applies only to an unset TMPDIR.
func (w *walker) expand(e *syntax.Expansion, name, value string, ok, local bool, st *state, mode wordMode, quoted bool) (string, bool, bool) {
	arg, lit := plainWord(e.Word)
	if !lit || strings.ContainsAny(arg, "*?[") {
		return "", false, false
	}
	switch e.Op {
	case syntax.RemSmallSuffix, syntax.RemLargeSuffix:
		if !ok {
			return "", false, false
		}
		value = strings.TrimSuffix(value, arg)
	case syntax.RemSmallPrefix, syntax.RemLargePrefix:
		if !ok {
			return "", false, false
		}
		value = strings.TrimPrefix(value, arg)
	case syntax.DefaultUnset, syntax.DefaultUnsetOrNull:
		if name != "TMPDIR" || !w.inMktemp || st.localsOpaque || slices.Contains(w.assigned, name) {
			return "", false, false
		}
		if !ok || value == "" && e.Op == syntax.DefaultUnsetOrNull {
			value = arg
		}
	default:
		return "", false, false
	}
	if value == "" {
		return "", false, false
	}
	return value, quoted || mode == assignmentWord || simpleRedirectValue(value), local
}

// plainWord is a word made only of literal text and quotes, as written: no
// expansion of any kind, so reading it runs nothing.
func plainWord(word *syntax.Word) (string, bool) {
	if word == nil {
		return "", true
	}
	var b strings.Builder
	for _, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if strings.ContainsAny(p.Value, "\\~") {
				return "", false
			}
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, dp := range p.Parts {
				l, ok := dp.(*syntax.Lit)
				if !ok || strings.Contains(l.Value, "\\") {
					return "", false
				}
				b.WriteString(l.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

func printWord(word *syntax.Word) string {
	var buf bytes.Buffer
	if err := syntax.NewPrinter().Print(&buf, word); err != nil {
		return "$?"
	}
	return buf.String()
}

// unescapeUnquoted applies unquoted backslash escapes: \x is x, and a
// backslash-newline is a line continuation.
func unescapeUnquoted(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			if s[i] != '\n' {
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// unescapeDouble applies the escapes that work inside double quotes.
func unescapeDouble(s string) string { return unescapeBefore(s, "$`\"\\") }

// unescapeHeredoc applies the escapes that work in a here-document the shell
// expands: those of double quotes, except that a quote is ordinary text.
func unescapeHeredoc(s string) string { return unescapeBefore(s, "$`\\") }

// unescapeBefore drops a backslash before any of the characters in special,
// and a backslash-newline, a line continuation.
func unescapeBefore(s, special string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			if s[i+1] == '\n' {
				i++
				continue
			}
			if strings.IndexByte(special, s[i+1]) >= 0 {
				b.WriteByte(s[i+1])
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// ansiC decodes a $'…' body. An escape it does not decode makes the word
// non-literal.
func ansiC(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch c := s[i]; c {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case '\\', '\'', '"', '?':
			b.WriteByte(c)
		case 'x':
			n, v := hexDigits(s[i+1:], 2)
			if n == 0 {
				return "", false
			}
			b.WriteByte(byte(v))
			i += n
		case '0', '1', '2', '3', '4', '5', '6', '7':
			n, v := octDigits(s[i:], 3)
			b.WriteByte(byte(v))
			i += n - 1
		default:
			return "", false
		}
	}
	return b.String(), true
}

func hexDigits(s string, max int) (n, v int) {
	for n < max && n < len(s) {
		c := s[n]
		switch {
		case c >= '0' && c <= '9':
			v = v*16 + int(c-'0')
		case c >= 'a' && c <= 'f':
			v = v*16 + int(c-'a'+10)
		case c >= 'A' && c <= 'F':
			v = v*16 + int(c-'A'+10)
		default:
			return n, v
		}
		n++
	}
	return n, v
}

func octDigits(s string, max int) (n, v int) {
	for n < max && n < len(s) && s[n] >= '0' && s[n] <= '7' {
		v = v*8 + int(s[n]-'0')
		n++
	}
	return n, v
}

// resolveDir joins a literal directory onto the state's cwd.
func (s *state) resolveDir(dir string) (string, bool) {
	if filepath.IsAbs(dir) {
		return filepath.Clean(dir), true
	}
	if !s.cwdKnown {
		return "", false
	}
	return filepath.Join(s.cwd, dir), true
}

// arithAssigns reports an arithmetic operator that assigns to its left side.
func arithAssigns(op syntax.BinAritOperator) bool {
	switch op {
	case syntax.Assgn, syntax.AddAssgn, syntax.SubAssgn, syntax.MulAssgn, syntax.QuoAssgn, syntax.RemAssgn,
		syntax.AndAssgn, syntax.OrAssgn, syntax.XorAssgn, syntax.ShlAssgn, syntax.ShrAssgn:
		return true
	}
	return false
}
