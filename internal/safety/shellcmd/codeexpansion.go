package shellcmd

import (
	"maps"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// runsHiddenCode reports a construct in f that may run code the walk never
// sees as a call: code the shell runs while it expands a word or evaluates
// an expression, out of a value the text does not show. Such a script is
// read as unavailable (ReasonCodeExpansion), never as the calls around it.
// top is set for the command line itself, never for a nested script (sh -c,
// a heredoc, eval's words), whose names and positional parameters come from
// the command that runs it.
//
// The constructs are:
//   - where zsh may run the script (zsh), a glob qualifier group that is not
//     a plain select-or-order group (zshQualifier): (e:'cmd':), (+func), and
//     any other code or modifier Bash reads as an extglob (*(...), ?(...),
//     +(...), @(...), !(...)); and zsh's $~name, $=name, $^name and $+name,
//     which Bash reads as literal text, where $~ globs the value with any
//     qualifier it holds. Only a group written directly in a [[ ]] operand
//     or a case pattern is exempt: those match text and never files. One in
//     a command or process substitution there is checked like any other;
//   - arithmetic that reads a value it does not know to be an integer: Bash
//     evaluates a variable's text as an expression, so a value such as
//     a[$(cmd)] runs cmd through its subscript. This covers $((...)),
//     $[...], ((...)), let, for ((...)), [[ x -eq y ]] and the other
//     arithmetic tests, any array's subscript (${a[x]}, a[x]=v; an
//     associative declaration is not trusted, since it may not run or, in
//     Bash 3.2, not exist), a ${v:offset:length} slice, and an assignment to
//     a name declared with the integer attribute (declare -i);
//   - [[ -v name ]] with a name that is not literal or holds a subscript;
//   - ${!name} (the named variable's value, subscript included) and
//     ${name@P} (the value expanded as a prompt, command substitutions run);
//   - an assignment to BASH_ENV or ZDOTDIR (a file a later shell runs first)
//     or a PS4 whose value expands anything (it runs on every traced line).
//
// An arithmetic operand is known to be an integer when it is an integer
// literal, an operator, a length (${#name}), one of the special parameters
// the shell sets itself ($#, $?, $$, $!), or, on the command line only, a
// positional parameter the command never assigns. Any other name is
// unknown, with one exception (literalIntegers): a lower-case name a
// straight-line command line assigned an integer literal earlier, with
// nothing between that may change it out of sight.
func runsHiddenCode(f *syntax.File, zsh, top bool) bool {
	r := newHiddenCodeReader(f, top)
	if r.hook {
		return true
	}
	// A builtin or a loop that sets a name with the integer attribute has
	// the shell evaluate the text it sets.
	for name := range r.text {
		if r.integer[name] || r.anyInteger {
			return true
		}
	}
	known := map[string]bool{}
	for _, s := range f.Stmts {
		r.known, known = r.statement(s, known)
		found := false
		syntax.Walk(s, func(n syntax.Node) bool {
			if found || n == nil {
				return !found
			}
			found = r.runs(n, zsh)
			return !found
		})
		if found {
			return true
		}
	}
	return false
}

// nameAssigningBuiltins set the variables their words name, to any text.
var nameAssigningBuiltins = map[string]bool{
	"read": true, "mapfile": true, "readarray": true, "getopts": true, "printf": true, "wait": true,
}

// definingBuiltins define something that later runs as shell code, or a
// name with attributes, out of sight of the text (an alias, a function, a
// module's builtins, a code-running hook): no name in the script is then
// known to hold an integer.
var definingBuiltins = map[string]bool{
	"alias": true, "enable": true, "autoload": true, "functions": true, "zmodload": true, "emulate": true,
	"fc": true, "r": true, "sched": true, "zle": true, "bindkey": true, "bind": true, "complete": true,
	"compgen": true, "integer": true, "float": true, "private": true,
}

// stateBuiltins may set a variable the text does not name plainly, or change
// how later words are read: a literal integer assigned before one of them is
// no longer known. printf, print, wait and stat do so only with an option
// (stateBuiltinOption).
var stateBuiltins = map[string]bool{
	"read": true, "mapfile": true, "readarray": true, "getopts": true, "getln": true, "vared": true,
	"zparseopts": true, "zstyle": true, "zformat": true, "strftime": true, "zstat": true,
	"zregexparse": true, "pcre_match": true, "sysread": true, "sysopen": true, "syswrite": true,
	"zsocket": true, "ztcp": true, "zpty": true, "zselect": true, "zsystem": true, "zgetattr": true,
	"zlistattr": true, "zcurses": true, "syserror": true, "set": true, "unset": true, "setopt": true,
	"unsetopt": true, "shopt": true, "compadd": true, "compset": true, "comparguments": true,
	"compdescribe": true, "compfiles": true, "compgroups": true, "compquote": true, "comptags": true,
	"comptry": true, "compvalues": true, "compcall": true, "compctl": true,
}

// stateBuiltinOption is the option letter with which a builtin stores into
// a variable: printf -v, print -v, wait -p, stat -A or -H (zsh/stat).
var stateBuiltinOption = map[string]string{"printf": "v", "print": "v", "wait": "p", "stat": "AH"}

// precommandWords run the words after them as the command: builtin and
// command (with their options), and zsh's noglob and nocorrect.
var precommandWords = map[string]bool{"builtin": true, "command": true, "noglob": true, "nocorrect": true}

// zshLowerSpecials are lower-case names zsh itself sets, ties or computes.
var zshLowerSpecials = map[string]bool{
	"argv": true, "status": true, "pipestatus": true, "reply": true, "match": true, "mbegin": true,
	"mend": true, "dirstack": true, "mapfile": true, "path": true, "cdpath": true, "fpath": true,
	"manpath": true, "mailpath": true, "module_path": true, "fignore": true, "psvar": true, "watch": true,
	"signals": true, "histchars": true, "prompt": true, "options": true, "commands": true,
	"functions": true, "aliases": true, "galiases": true, "saliases": true, "builtins": true,
	"parameters": true, "modules": true, "jobtexts": true, "jobdirs": true, "jobstates": true,
	"nameddirs": true, "userdirs": true, "usergroups": true, "history": true, "historywords": true,
	"termcap": true, "terminfo": true, "langinfo": true, "errnos": true, "sysparams": true,
	"epochtime": true, "funcstack": true, "funcfiletrace": true, "funcsourcetrace": true,
	"functrace": true, "patchars": true, "reswords": true, "keymaps": true, "widgets": true,
	"killring": true, "region_highlight": true, "zsh_eval_context": true, "zsh_scheduled_events": true,
	"registers": true, "dis_aliases": true, "dis_galiases": true, "dis_saliases": true,
	"dis_functions": true, "dis_builtins": true, "dis_reswords": true, "dis_patchars": true,
}

var (
	shellName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// literalName is a name the literal-integer exception may cover: lower
	// case, so none of the upper-case variables a shell sets or computes
	// (_, REPLY, OPTARG, PWD, BASH_COMMAND, ...).
	literalName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	positional  = regexp.MustCompile(`^[1-9][0-9]*$`)
	// zshPositionalAssign is a word zsh reads as an assignment to a
	// positional parameter (1=v) and Bash as a command name.
	zshPositionalAssign = regexp.MustCompile(`^[0-9]+(?:\[[^]]*\])?\+?=`)
	intLiteral          = regexp.MustCompile(`^(?:[0-9]+#[0-9A-Za-z@_]+|0[xX][0-9A-Fa-f]+|[0-9]+)$`)
	// constantArith is expression text with no name in it: digits,
	// operators, parentheses and blanks.
	constantArith = regexp.MustCompile(`^[0-9+\-*/%<>=!&|^~?:(), \t]*$`)
	// literalVarName is a [[ -v ]] operand that evaluates nothing: a name,
	// or an element at a literal index.
	literalVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\[[0-9]+\])?$`)
)

type hiddenCodeReader struct {
	// opaque is set by a construct that may assign or define anything (and
	// for a nested script): no name is then known to hold an integer.
	opaque bool
	// positional is set when the command line's positional parameters are
	// the ones the shell started with: the script never assigns them.
	positional bool
	// declared are the names a declaration builtin names: one may have made
	// the name read-only, so a later literal assignment may not take.
	declared map[string]bool
	// integer are the names declared with the integer attribute; anyInteger
	// is set when a declaration's words cannot be read, so any name may be.
	integer    map[string]bool
	anyInteger bool
	// text are the names a builtin, a loop or a ${name:=word} may set to
	// any text.
	text map[string]bool
	// hook is set by a quoted declaration of BASH_ENV, ZDOTDIR or PS4.
	hook bool
	// exempt are the extglob nodes written directly in a [[ ]] operand or a
	// case pattern, which match text and never files.
	exempt map[*syntax.ExtGlob]bool
	// known are the names holding a literal integer while the statement
	// being read runs (literalIntegers).
	known map[string]bool
}

func newHiddenCodeReader(f *syntax.File, top bool) *hiddenCodeReader {
	r := &hiddenCodeReader{
		opaque: !top, positional: top, declared: map[string]bool{}, integer: map[string]bool{},
		text: map[string]bool{}, exempt: map[*syntax.ExtGlob]bool{},
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.Assign:
			if x.Name != nil && x.Name.Value == "argv" {
				r.positional = false // zsh's argv is the positional parameters
			}
		case *syntax.DeclClause:
			r.declaration(x)
		case *syntax.FuncDecl:
			r.opaque = true // a function's calls give it positional parameters and may set any name
		case *syntax.ForClause:
			if it, ok := x.Loop.(*syntax.WordIter); ok && it.Name != nil {
				if x.Select {
					r.setText("REPLY")
				}
				r.setText(it.Name.Value)
			}
		case *syntax.ParamExp:
			if x.Param != nil && x.Exp != nil && (x.Exp.Op == syntax.AssignUnset || x.Exp.Op == syntax.AssignUnsetOrNull) {
				r.setText(x.Param.Value)
			}
		case *syntax.CallExpr:
			r.call(x)
		case *syntax.TestClause:
			r.exemptTest(x.X)
		case *syntax.CaseClause:
			for _, item := range x.Items {
				for _, p := range item.Patterns {
					r.exemptWord(p)
				}
			}
		}
		return true
	})
	if r.opaque {
		r.positional = false
	}
	return r
}

// exemptTest marks the extglobs written directly in a [[ ]] operand. One in
// a substitution or an expansion inside the operand is not marked: zsh runs
// its qualifiers when it expands that nested word.
func (r *hiddenCodeReader) exemptTest(e syntax.TestExpr) {
	switch x := e.(type) {
	case *syntax.Word:
		r.exemptWord(x)
	case *syntax.BinaryTest:
		r.exemptTest(x.X)
		r.exemptTest(x.Y)
	case *syntax.UnaryTest:
		r.exemptTest(x.X)
	case *syntax.ParenTest:
		r.exemptTest(x.X)
	}
}

// exemptWord marks the extglobs that are parts of w itself.
func (r *hiddenCodeReader) exemptWord(w *syntax.Word) {
	if w == nil {
		return
	}
	for _, part := range w.Parts {
		if g, ok := part.(*syntax.ExtGlob); ok {
			r.exempt[g] = true
		}
	}
}

// setText records a name set to any text.
func (r *hiddenCodeReader) setText(name string) {
	r.text[name] = true
}

// declaration records what a declaration builtin does to its names: the
// integer (-i) and reference (-n) attributes, and that it named them at all.
// A word it cannot read may be any of those, or any name.
func (r *hiddenCodeReader) declaration(d *syntax.DeclClause) {
	var integer bool
	if d.Variant.Value == "nameref" {
		r.opaque = true
	}
	for _, a := range d.Args {
		if a.Name != nil || a.Value == nil {
			continue
		}
		v, ok := plainWord(a.Value)
		switch {
		case !ok:
			r.opaque, r.anyInteger = true, true
		case strings.HasPrefix(v, "-") || strings.HasPrefix(v, "+"):
			integer = integer || strings.Contains(v, "i")
			if strings.Contains(v, "n") && d.Variant.Value != "export" && d.Variant.Value != "readonly" {
				r.opaque = true // a name reference sets the variable it names
			}
		default:
			// A quoted name, as in export 'NAME'=v: its value is text.
			name, _, _ := strings.Cut(v, "=")
			r.setText(name)
			r.declared[name] = true
			r.opaque = r.opaque || !shellName.MatchString(name)
			r.hook = r.hook || name == "BASH_ENV" || name == "ZDOTDIR" || name == "PS4"
		}
	}
	for _, a := range d.Args {
		if a.Name == nil {
			continue
		}
		r.declared[a.Name.Value] = true
		if integer {
			r.integer[a.Name.Value] = true
		}
	}
}

// commandArgs is the call's words from the command it runs on, after
// builtin, command (and its options), noglob and nocorrect. ok is false
// when one of those words is not literal, so the command is not known.
func commandArgs(c *syntax.CallExpr) (args []*syntax.Word, ok bool) {
	args = c.Args
	for len(args) > 0 {
		name, lit := plainWord(args[0])
		if !lit {
			return nil, false
		}
		if !precommandWords[name] && !(len(args) < len(c.Args) && strings.HasPrefix(name, "-")) {
			break
		}
		args = args[1:]
	}
	return args, true
}

// call records the names a builtin sets to any text, and a call that may
// set or define names the text does not show: eval, source, trap, a
// defining builtin (definingBuiltins), mapfile's -C callback, or a command
// whose name is not literal. set, and zsh's 1=v, assign the positional
// parameters.
func (r *hiddenCodeReader) call(c *syntax.CallExpr) {
	args, ok := commandArgs(c)
	if !ok {
		r.opaque = true
		return
	}
	if len(args) == 0 {
		return
	}
	name, _ := plainWord(args[0])
	switch {
	case name == "eval" || name == "source" || name == "." || name == "trap" || definingBuiltins[name]:
		r.opaque = true
		return
	case name == "set" || zshPositionalAssign.MatchString(name):
		r.positional = false
	}
	if !nameAssigningBuiltins[name] {
		return
	}
	// read and select set REPLY, getopts OPTARG, mapfile MAPFILE when no
	// name is given.
	for _, implicit := range []string{"REPLY", "OPTARG", "MAPFILE"} {
		r.setText(implicit)
	}
	for _, arg := range args[1:] {
		v, ok := plainWord(arg)
		if !ok || v == "-C" && (name == "mapfile" || name == "readarray") {
			r.opaque = true
			return
		}
		if base, _, _ := strings.Cut(v, "["); shellName.MatchString(base) {
			r.setText(base)
		}
	}
}

// statement gives the names known to hold a literal integer while s runs
// (during) and after it, from those known before it. This is the literal
// integer exception: on the command line (not opaque), a statement that
// assigns only, such as n=3, makes a lower-case name never declared known;
// it stays known through straight-line statements (calls, pipelines,
// arithmetic and tests, no control flow) that do not assign it other than
// by arithmetic, which stores an integer, and run no builtin that may set a
// name out of sight (stateBuiltins). Anything else forgets every name.
func (r *hiddenCodeReader) statement(s *syntax.Stmt, before map[string]bool) (during, after map[string]bool) {
	if r.opaque || !straightLine(s) {
		return nil, map[string]bool{}
	}
	during = maps.Clone(before)
	changes := false
	syntax.Walk(s, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.Assign:
			if x.Name != nil {
				delete(during, x.Name.Value)
			}
		case *syntax.ParamExp:
			if x.Param != nil && x.Exp != nil && (x.Exp.Op == syntax.AssignUnset || x.Exp.Op == syntax.AssignUnsetOrNull) {
				delete(during, x.Param.Value)
			}
		case *syntax.WordIter:
			if x.Name != nil {
				delete(during, x.Name.Value)
			}
		case *syntax.CallExpr:
			changes = changesState(x)
		}
		return !changes
	})
	if changes {
		return nil, map[string]bool{}
	}
	after = maps.Clone(during)
	if c, ok := s.Cmd.(*syntax.CallExpr); ok && len(c.Args) == 0 && !s.Negated {
		for _, a := range c.Assigns {
			if a.Name == nil {
				continue
			}
			name := a.Name.Value
			v, lit := plainWord(a.Value)
			if lit && a.Value != nil && signedInteger(v) && !a.Append && !a.Naked && a.Index == nil &&
				a.Array == nil && literalName.MatchString(name) && !zshLowerSpecials[name] && !r.declared[name] {
				after[name] = true
			} else {
				delete(after, name)
			}
		}
	}
	return during, after
}

// straightLine reports a statement with no control flow: a call, a
// declaration, an arithmetic command, a test, or a pipeline or timed run of
// those, in the foreground.
func straightLine(s *syntax.Stmt) bool {
	if s == nil || s.Background || s.Coprocess {
		return false
	}
	switch x := s.Cmd.(type) {
	case *syntax.CallExpr, *syntax.DeclClause, *syntax.ArithmCmd, *syntax.LetClause, *syntax.TestClause:
		return true
	case *syntax.BinaryCmd:
		return (x.Op == syntax.Pipe || x.Op == syntax.PipeAll) && straightLine(x.X) && straightLine(x.Y)
	case *syntax.TimeClause:
		return x.Stmt == nil || straightLine(x.Stmt)
	}
	return false
}

// changesState reports a call that may set a name out of sight: one whose
// command is not literal, or a builtin in stateBuiltins (or one in
// stateBuiltinOption with its storing option).
func changesState(c *syntax.CallExpr) bool {
	args, ok := commandArgs(c)
	if !ok {
		return true
	}
	if len(args) == 0 {
		return false
	}
	name, _ := plainWord(args[0])
	if stateBuiltins[name] || name == "shift" && len(args) > 1 && !allPlainIntegers(args[1:]) {
		return true
	}
	letters, ok := stateBuiltinOption[name]
	if !ok {
		return false
	}
	for _, arg := range args[1:] {
		v, lit := plainWord(arg)
		if !lit {
			return true
		}
		if v == "--" || !strings.HasPrefix(v, "-") {
			return false
		}
		if strings.ContainsAny(v[1:], letters) {
			return true
		}
	}
	return false
}

// allPlainIntegers reports words that are each a literal integer.
func allPlainIntegers(words []*syntax.Word) bool {
	for _, w := range words {
		if v, ok := plainWord(w); !ok || !intLiteral.MatchString(v) {
			return false
		}
	}
	return true
}

// integerName reports a name that holds a known integer where it is read:
// a special parameter the shell sets itself, an unassigned positional
// parameter on the command line, or a literal integer (statement).
func (r *hiddenCodeReader) integerName(name string) bool {
	switch {
	case name == "#" || name == "?" || name == "$" || name == "!":
		return true
	case positional.MatchString(name):
		return r.positional
	}
	return r.known[name]
}

// runs reports a node that may run code out of sight (runsHiddenCode).
func (r *hiddenCodeReader) runs(n syntax.Node, zsh bool) bool {
	switch x := n.(type) {
	case *syntax.ArithmExp:
		return !r.arith(x.X)
	case *syntax.ArithmCmd:
		return !r.arith(x.X)
	case *syntax.LetClause:
		for _, e := range x.Exprs {
			if !r.arith(e) {
				return true
			}
		}
	case *syntax.CStyleLoop:
		return !r.arith(x.Init) || !r.arith(x.Cond) || !r.arith(x.Post)
	case *syntax.ParamExp:
		return r.paramRuns(x)
	case *syntax.Assign:
		return r.assignRuns(x)
	case *syntax.TestClause:
		return r.testRuns(x.X)
	case *syntax.ExtGlob:
		return zsh && !r.exempt[x] && (x.Pattern == nil || !zshQualifier.MatchString("("+x.Pattern.Value+")"))
	case *syntax.Word:
		return zsh && zshParamFlag(x.Parts)
	case *syntax.DblQuoted:
		return zsh && zshParamFlag(x.Parts)
	}
	return false
}

// zshParamFlag reports a $ that Bash reads as text followed by ~, =, ^ or +,
// which zsh reads as a parameter expansion with that flag ($~name globs the
// value, qualifiers and all).
func zshParamFlag(parts []syntax.WordPart) bool {
	for i := 0; i+1 < len(parts); i++ {
		l, ok := parts[i].(*syntax.Lit)
		if !ok || !strings.HasSuffix(l.Value, "$") || strings.HasSuffix(l.Value, `\$`) {
			continue
		}
		if next, ok := parts[i+1].(*syntax.Lit); ok && next.Value != "" && strings.ContainsRune("~=^+", rune(next.Value[0])) {
			return true
		}
	}
	return false
}

func (r *hiddenCodeReader) paramRuns(p *syntax.ParamExp) bool {
	switch {
	case p.Excl && p.Names == 0 && !wholeArray(p.Index):
		return true // ${!name}: the value names the variable, subscript and all
	case p.Exp != nil && p.Exp.Op == syntax.OtherParamOps && strings.Contains(printWord(p.Exp.Word), "P"):
		return true // ${name@P}: prompt expansion runs command substitutions
	case p.Index != nil && !wholeArray(p.Index) && !r.arith(p.Index):
		return true
	case p.Slice != nil && (!r.arith(p.Slice.Offset) || !r.arith(p.Slice.Length)):
		return true
	}
	return false
}

func (r *hiddenCodeReader) assignRuns(a *syntax.Assign) bool {
	if a.Name == nil {
		return false
	}
	name := a.Name.Value
	if a.Index != nil && !r.arith(a.Index) {
		return true
	}
	if a.Array != nil {
		for _, e := range a.Array.Elems {
			if e.Index != nil && !r.arith(e.Index) {
				return true
			}
			if (r.integer[name] || r.anyInteger) && !r.arithWord(e.Value) {
				return true
			}
		}
	}
	if a.Value != nil && (r.integer[name] || r.anyInteger) && !r.arithWord(a.Value) {
		return true
	}
	switch name {
	case "BASH_ENV", "ZDOTDIR":
		return !a.Naked
	case "PS4":
		v, ok := plainWord(a.Value)
		return !ok || strings.ContainsAny(v, "$`")
	}
	return false
}

// testRuns reports a [[ ]] expression that evaluates arithmetic on a value
// not known to be an integer, or tests a variable whose name may hold a
// subscript.
func (r *hiddenCodeReader) testRuns(e syntax.TestExpr) bool {
	switch x := e.(type) {
	case *syntax.BinaryTest:
		switch x.Op {
		case syntax.TsEql, syntax.TsNeq, syntax.TsLeq, syntax.TsGeq, syntax.TsLss, syntax.TsGtr:
			return !r.testOperand(x.X) || !r.testOperand(x.Y)
		}
		return r.testRuns(x.X) || r.testRuns(x.Y)
	case *syntax.UnaryTest:
		if x.Op == syntax.TsVarSet || x.Op == syntax.TsRefVar {
			w, ok := x.X.(*syntax.Word)
			if !ok {
				return true
			}
			v, lit := plainWord(w)
			return !lit || !literalVarName.MatchString(v)
		}
		return r.testRuns(x.X)
	case *syntax.ParenTest:
		return r.testRuns(x.X)
	}
	return false
}

func (r *hiddenCodeReader) testOperand(e syntax.TestExpr) bool {
	w, ok := e.(*syntax.Word)
	return ok && r.arithWord(w)
}

// arith reports an arithmetic expression that reads only values known to
// be integers. An assignment's plain target is written, not read.
func (r *hiddenCodeReader) arith(e syntax.ArithmExpr) bool {
	switch x := e.(type) {
	case nil:
		return true
	case *syntax.Word:
		return r.arithWord(x)
	case *syntax.BinaryArithm:
		if x.Op != syntax.Assgn || !plainArithName(x.X) {
			if !r.arith(x.X) {
				return false
			}
		}
		return r.arith(x.Y)
	case *syntax.UnaryArithm:
		return r.arith(x.X)
	case *syntax.ParenArithm:
		return r.arith(x.X)
	}
	return false
}

// arithWord reports a word whose text, evaluated as arithmetic, reads only
// values known to be integers. A name alone is a variable read; a name
// joined to other text is a name the text does not show.
func (r *hiddenCodeReader) arithWord(w *syntax.Word) bool {
	if w == nil {
		return true
	}
	return r.arithParts(w.Parts)
}

func (r *hiddenCodeReader) arithParts(parts []syntax.WordPart) bool {
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit:
			switch {
			case intLiteral.MatchString(p.Value), constantArith.MatchString(p.Value):
			case len(parts) == 1 && shellName.MatchString(p.Value):
				if !r.integerName(p.Value) {
					return false
				}
			default:
				return false
			}
		case *syntax.SglQuoted:
			if p.Dollar || !intLiteral.MatchString(p.Value) {
				return false
			}
		case *syntax.DblQuoted:
			if !r.arithParts(p.Parts) {
				return false
			}
		case *syntax.ParamExp:
			if !r.arithParam(p) {
				return false
			}
		case *syntax.ArithmExp:
			// Its own expression is read where the walk reaches it.
		default:
			return false // a substitution's output, a glob, a brace
		}
	}
	return true
}

// arithParam reports a parameter expansion whose value is a known integer:
// a length, or a name that holds one (integerName), never an element of an
// array.
func (r *hiddenCodeReader) arithParam(p *syntax.ParamExp) bool {
	if p.Param == nil {
		return false
	}
	name := p.Param.Value
	if p.Length && !p.Excl && p.Exp == nil && p.Slice == nil && p.Repl == nil {
		return true
	}
	if p.Excl || p.Length || p.Slice != nil || p.Repl != nil || len(p.Modifiers) > 0 || p.NestedParam != nil ||
		p.Flags != nil || p.Width || p.IsSet || p.Names != 0 || p.Index != nil {
		return false
	}
	if p.Exp != nil {
		switch p.Exp.Op {
		case syntax.DefaultUnset, syntax.DefaultUnsetOrNull:
			return r.integerName(name) && r.arithWord(p.Exp.Word)
		case syntax.AlternateUnset, syntax.AlternateUnsetOrNull:
			return r.arithWord(p.Exp.Word)
		}
		return false
	}
	return r.integerName(name)
}

// wholeArray is an index of @ or *: every element, not an expression.
func wholeArray(index syntax.ArithmExpr) bool {
	w, ok := index.(*syntax.Word)
	if !ok {
		return false
	}
	v, lit := plainWord(w)
	return lit && (v == "@" || v == "*")
}

// plainArithName reports an arithmetic operand that is a bare name.
func plainArithName(e syntax.ArithmExpr) bool {
	w, ok := e.(*syntax.Word)
	if !ok || len(w.Parts) != 1 {
		return false
	}
	l, ok := w.Parts[0].(*syntax.Lit)
	return ok && shellName.MatchString(l.Value)
}

// signedInteger reports an integer literal with an optional sign.
func signedInteger(v string) bool {
	if len(v) > 1 && (v[0] == '-' || v[0] == '+') {
		v = v[1:]
	}
	return intLiteral.MatchString(v)
}
