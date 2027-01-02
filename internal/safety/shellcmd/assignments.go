package shellcmd

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

func (s *state) forgetLocals() {
	s.locals = nil
	s.localsOpaque = true
}

// carry marks the current locals as carried.
func (s *state) carry() {
	carried := maps.Clone(s.carried)
	if carried == nil {
		carried = make(map[string]bool, len(s.locals))
	}
	for name := range s.locals {
		carried[name] = true
	}
	s.carried = carried
}

// readsCarried reports a word that expands a carried local.
func (s *state) readsCarried(word *syntax.Word) bool {
	if !s.carryAll && len(s.carried) == 0 {
		return false
	}
	found := false
	syntax.Walk(word, func(n syntax.Node) bool {
		if p, ok := n.(*syntax.ParamExp); ok && p.Param != nil {
			_, local := s.locals[p.Param.Value]
			found = found || local && (s.carryAll || s.carried[p.Param.Value])
		}
		return !found
	})
	return found
}

// A standalone assignment updates the current shell. A call's assignment
// prefix is analysed on a copy because its operands and redirects still
// expand in the caller, before the prefix changes the command environment.
//
// It returns the value the assignment gives, and whether that value is read:
// an array assignment, an appended value and an unreadable word are not.
func (w *walker) localAssign(a *syntax.Assign, st *state) (string, bool) {
	value, literal, _ := w.wordValueMode(a.Value, st, assignmentWord)
	if made, ok := w.mktempValue(a.Value, st); ok {
		value, literal = made, true
	}
	if a.Array != nil {
		w.substitutionsIn(a.Array, st)
	}
	if a.Index != nil {
		w.substitutionsIn(a.Index, st)
	}
	read := literal && !a.Append && a.Index == nil && a.Array == nil && !strings.ContainsRune(value, 0)
	if a.Name == nil || st.localsOpaque {
		return value, read
	}
	name := a.Name.Value
	delete(st.locals, name)
	if !read {
		return value, false
	}
	// These Bash parameters read computed values, have special attributes,
	// or govern the evaluation of other words. They are not ordinary locals.
	switch name {
	case "RANDOM", "SRANDOM", "SECONDS", "LINENO", "EPOCHSECONDS", "EPOCHREALTIME",
		"BASH_MONOSECONDS", "BASH_SUBSHELL", "BASHPID", "BASH_COMMAND", "BASH_ARGC",
		"BASH_ARGV", "BASH_LINENO", "BASH_SOURCE", "FUNCNAME", "DIRSTACK", "GROUPS",
		"PIPESTATUS", "BASH_REMATCH", "BASH_VERSINFO", "UID", "EUID", "_",
		"PWD", "OLDPWD", "OPTIND", "SHELLOPTS", "BASHOPTS", "BASH_COMPAT":
		return value, read
	case "IFS":
		st.forgetLocals()
		return value, read
	}
	if st.locals == nil {
		st.locals = make(map[string]string)
	}
	st.locals[name] = value
	if st.carried[name] {
		st.carried = maps.Clone(st.carried)
		delete(st.carried, name)
	}
	return value, read
}

func simpleRedirectValue(value string) bool {
	return value != "" && !strings.ContainsAny(value, " \t\r\n*?[\\")
}

// Calls into shell builtins may write variables through names, attributes,
// arithmetic or hooks. Reuse the read-only program table for the builtins it
// covers. A command resolved through an unknown word can also be a builtin.
func (s *state) afterCall(ws *words) {
	if !ws.lit[0] {
		s.forgetLocals()
		return
	}
	// printf is a shell mutator only in its assignment form. A dynamic
	// first argument might select that form.
	if ws.val[0] == "printf" && (ws.len() == 1 || !printfAssigns(ws.val[1], ws.lit[1])) {
		return
	}
	if !statefulBuiltin(ws.val[0]) {
		return
	}
	if keepsLocals(ws) {
		s.carryAll = true
	} else {
		s.forgetLocals()
	}
}

// keepsLocals reports a builtin that cannot change a variable that later
// commands read: exit, a set that only chooses how errors stop the script,
// and a file or string test. A test with -v or -R may evaluate a subscript,
// and zsh evaluates the operands of a numeric comparison.
func keepsLocals(ws *words) bool {
	args := ws.val[1:]
	switch ws.val[0] {
	case "exit":
		return true
	case "set":
		return len(args) > 0 && !slices.Contains(ws.lit, false) &&
			!slices.ContainsFunc(args, func(a string) bool { return !errorOption.MatchString(a) })
	case "test", "[":
		return !slices.ContainsFunc(args, func(a string) bool {
			switch a {
			case "-v", "-R", "-eq", "-ne", "-lt", "-le", "-gt", "-ge":
				return true
			}
			return false
		}) && !slices.ContainsFunc(ws.lit[1:], func(lit bool) bool { return !lit })
	}
	return false
}

// errorOption is a set word that only chooses how errors stop the script.
var errorOption = regexp.MustCompile(`^(?:[-+][eu]+o?|pipefail|errexit|nounset|[-+]o)$`)

func statefulBuiltin(name string) bool {
	switch name {
	case "cd", "echo", "pwd", "true", "false", ":":
		return false
	case "print", "vared", "strftime", "sysread", "sysopen", "zparseopts", "zstyle", "zstat", "zselect", "zsocket", "ztcp", "ztie",
		"zformat", "zregexparse", "zpty", "zcurses", "zmodload", "autoload", "functions", "emulate", "setopt", "unsetopt", "integer", "float":
		return true // zsh's own, which may set a variable or define a function
	default:
		return interp.IsBuiltin(name)
	}
}

// Loop bodies may run again with different bindings. Shell-wide changes in
// any iteration also make the context after the loop opaque.
func mayMutateShell(node syntax.Node) bool {
	mutates := false
	syntax.Walk(node, func(n syntax.Node) bool {
		if mutates {
			return false
		}
		switch x := n.(type) {
		case *syntax.FuncDecl, *syntax.DeclClause:
			mutates = true
		case *syntax.Assign:
			mutates = x.Name != nil && x.Name.Value == "IFS"
		case *syntax.CallExpr:
			if len(x.Args) > 0 {
				name := x.Args[0].Lit()
				mutates = name == "" || statefulBuiltin(name)
			}
		}
		return !mutates
	})
	return mutates
}

// Arithmetic, parameter assignment and named descriptors may modify
// bindings during word expansion. Use unknown incoming bindings rather than
// inferring a destination from a stale value.
func mutatingExpansion(node syntax.Node) bool {
	mutates := false
	syntax.Walk(node, func(n syntax.Node) bool {
		mutates = mutates || mutatingNode(n)
		return !mutates
	})
	return mutates
}

// mutatingNode is mutatingExpansion for a node without what is in it.
func mutatingNode(n syntax.Node) bool {
	switch x := n.(type) {
	case *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.LetClause:
		return true
	case *syntax.ParamExp:
		return x.Index != nil || x.Exp != nil && (x.Exp.Op == syntax.AssignUnset || x.Exp.Op == syntax.AssignUnsetOrNull)
	case *syntax.Assign:
		return x.Index != nil
	case *syntax.Redirect:
		return x.N != nil && strings.HasPrefix(x.N.Value, "{")
	}
	return false
}

// mktempValue is the value of an assignment from $(mktemp ...) with literal
// arguments: a name in the directory mktemp creates it in, which is certain
// although the name is not. The name keeps the template's X's (or mktemp's
// default ones): no other call can name the same path. With -p/--tmpdir it
// is that directory; with -t, a bare template or none, TMPDIR (or /tmp when
// the environment has none); a template with a directory part is that path,
// relative to the working directory.
func (w *walker) mktempValue(word *syntax.Word, st *state) (string, bool) {
	cs := soleCmdSubst(word)
	if cs == nil || len(cs.Stmts) != 1 || cs.Stmts[0].Background || len(cs.Stmts[0].Redirs) > 0 {
		return "", false
	}
	ce, ok := cs.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(ce.Assigns) > 0 || len(ce.Args) == 0 {
		return "", false
	}
	if name, lit := plainWord(ce.Args[0]); !lit || name != "mktemp" {
		return "", false
	}
	// Inside a mktemp template, $TMPDIR is the environment's temporary
	// directory: either way the name lands under it.
	w.inMktemp = true
	defer func() { w.inMktemp = false }()
	args := []string{"mktemp"}
	for _, arg := range ce.Args[1:] {
		v, lit := w.mktempWord(arg, st)
		if !lit {
			return "", false
		}
		args = append(args, v)
	}
	// The temporary directory: the script's own literal TMPDIR when it set
	// one, the environment's otherwise (mktemp's /tmp when there is none).
	// A TMPDIR the script set to a value only known at run time, or locals
	// that cannot be read, leave it unknown: never guessed.
	tmp := w.tmp
	switch {
	case st.localsOpaque || slices.Contains(w.assigned, "TMPDIR"):
		v, set := st.locals["TMPDIR"]
		if !set || v == "" {
			return "", false
		}
		tmp = v
	case tmp == "":
		if tmp = defaultTempDir(runtime.GOOS, os.Getenv); tmp == "" {
			return "", false
		}
	}
	dir, template, underTmp := "", "", false
	for i := 1; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-d" || a == "-q" || a == "-u" || a == "--directory" || a == "--quiet" || a == "--dry-run":
		case a == "-t":
			underTmp = true
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				template = args[i+1] + ".XXXXXXXX"
				i++
			}
		case a == "-p" && i+1 < len(args):
			dir = args[i+1]
			i++
		case strings.HasPrefix(a, "--tmpdir"):
			dir = strings.TrimPrefix(strings.TrimPrefix(a, "--tmpdir"), "=")
			if dir == "" {
				dir = tmp
			}
		case strings.HasPrefix(a, "--suffix="):
		case strings.HasPrefix(a, "-"):
			return "", false
		default:
			if template != "" && !underTmp {
				return "", false
			}
			template = a
		}
	}
	switch {
	case template == "" && dir != "":
		template = filepath.Join(dir, "tmp.XXXXXXXXXX")
	case template == "":
		template = filepath.Join(tmp, "tmp.XXXXXXXXXX")
	case dir != "":
		template = filepath.Join(dir, filepath.Base(template))
	case underTmp:
		template = filepath.Join(tmp, filepath.Base(template))
	case !filepath.IsAbs(template):
		if !st.cwdKnown {
			return "", false
		}
		template = filepath.Join(st.cwd, template)
	}
	if !filepath.IsAbs(template) || !strings.Contains(template, "XXX") {
		return "", false
	}
	return filepath.Clean(template), true
}

// soleCmdSubst is the command substitution a word consists of, quoted or
// not, or nil.
func soleCmdSubst(word *syntax.Word) *syntax.CmdSubst {
	if word == nil || len(word.Parts) != 1 {
		return nil
	}
	switch p := word.Parts[0].(type) {
	case *syntax.CmdSubst:
		return p
	case *syntax.DblQuoted:
		if len(p.Parts) == 1 {
			cs, _ := p.Parts[0].(*syntax.CmdSubst)
			return cs
		}
	}
	return nil
}

// mktempWord reads one mktemp argument: plain text, or a word whose only
// expansions are parameters (a local, $TMPDIR, ${TMPDIR:-/tmp}). Nothing in
// it runs: a command substitution makes it unreadable.
func (w *walker) mktempWord(word *syntax.Word, st *state) (string, bool) {
	var b strings.Builder
	param := func(p *syntax.ParamExp, quoted bool) bool {
		v, ok, _ := w.param(p, st, assignmentWord, quoted)
		b.WriteString(v)
		return ok
	}
	for _, part := range word.Parts {
		switch p := part.(type) {
		case *syntax.Lit, *syntax.SglQuoted:
			v, ok := plainWord(&syntax.Word{Parts: []syntax.WordPart{p}})
			if !ok {
				return "", false
			}
			b.WriteString(v)
		case *syntax.ParamExp:
			if !param(p, false) {
				return "", false
			}
		case *syntax.DblQuoted:
			for _, dp := range p.Parts {
				switch q := dp.(type) {
				case *syntax.Lit:
					b.WriteString(q.Value)
				case *syntax.ParamExp:
					if !param(q, true) {
						return "", false
					}
				default:
					return "", false
				}
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

// defaultTempDir is where mktemp puts its file when TMPDIR is unset: /tmp
// on POSIX systems; on Windows, TMP, then TEMP, then %LOCALAPPDATA%\Temp.
// GetTempPath falls back to USERPROFILE, but the whole profile is not a
// temporary folder, so without one of these the target is unresolved ("").
func defaultTempDir(goos string, getenv func(string) string) string {
	if goos != "windows" {
		return "/tmp"
	}
	for _, k := range []string{"TMP", "TEMP"} {
		if v := getenv(k); v != "" {
			return v
		}
	}
	if v := strings.TrimRight(getenv("LOCALAPPDATA"), `\/`); v != "" {
		return v + `\Temp`
	}
	return ""
}
