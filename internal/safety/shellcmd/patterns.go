package shellcmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Wildcard stands, in a pattern WordPatterns returns, for a fragment of the
// word that is only known when the shell runs: it may be any text, slashes
// included.
const Wildcard = "\x00"

// maxWordPatterns bounds the patterns a product of a word's fragments
// gives; past it a fragment with several values is a Wildcard.
const maxWordPatterns = 16

// maxUnionPatterns bounds the values one fragment stands for (each value a
// variable is assigned, or a default and the value it stands in for): room
// for a few zsh =name words, each one path per PATH folder (commandPaths).
const maxUnionPatterns = 4 * maxBraceWords

// maxPatternDepth bounds how deep a variable's value, itself built from
// variables, is followed.
const maxPatternDepth = 3

// WordPatterns are the texts a word that is not literal (Call.Argv[k] or
// Redirect.Target, as written) may expand to, each with a Wildcard for what
// cannot be read. The word's literal text is kept; a leading ~ and $HOME are
// home; a variable the command assigns (vars, from Parsed.Vars and
// Call.Vars) is each value it is given, and a value that is itself not
// literal is read the same way; a command substitution that echoes literal
// words is those words; a leading unquoted =name, which zsh replaces with the
// path of the command name, is name in each directory of PATH (commandPaths),
// as the word of a ${NAME:-word}-style default or of a pattern replacement too;
// any other expansion is a Wildcard, except that an operator on a variable
// that holds such a path may keep it (param). Scope and order of the
// assignments are not known, so every value counts as one the word may see.
func WordPatterns(word string, vars []VarAssign, home string) []string {
	pats := patternsOf(word, vars, home, 0)
	for i, p := range pats {
		pats[i] = unmarkPaths.Replace(p)
	}
	return pats
}

// pathStart and pathEnd mark, in the patterns patternsOf builds, a path
// zsh's =name stands for (commandPaths), so that an operator on a variable
// that holds one can keep it (param). WordPatterns removes the marks.
const (
	pathStart = "\x01"
	pathEnd   = "\x02"
)

var unmarkPaths = strings.NewReplacer(pathStart, "", pathEnd, "")

func patternsOf(word string, vars []VarAssign, home string, depth int) []string {
	if depth > maxPatternDepth {
		return []string{Wildcard}
	}
	// The word as the one argument of a command, so its quotes are read.
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(": "+word), "")
	if err != nil || len(f.Stmts) != 1 {
		return []string{Wildcard}
	}
	ce, ok := f.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(ce.Args) != 2 || len(f.Stmts[0].Redirs) > 0 {
		return []string{Wildcard}
	}
	p := patterner{vars: vars, home: home, depth: depth}
	return p.parts(ce.Args[1].Parts, false, []string{""})
}

type patterner struct {
	vars  []VarAssign
	home  string
	depth int
}

// parts appends the patterns of parts to each of alts.
func (p patterner) parts(parts []syntax.WordPart, quoted bool, alts []string) []string {
	for i, part := range parts {
		var opts []string
		switch x := part.(type) {
		case *syntax.Lit:
			v := x.Value
			if !quoted && i == 0 && strings.HasPrefix(v, "=") && (len(v) > 1 || len(parts) > 1) {
				opts = p.commandPaths(unescapeUnquoted(v[1:]))
				break
			}
			if quoted {
				v = unescapeDouble(v)
			} else {
				if i == 0 && strings.HasPrefix(v, "~") && p.home != "" {
					if rest, ok := strings.CutPrefix(v, "~"); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
						v = p.home + rest
					}
				}
				v = unescapeUnquoted(v)
			}
			opts = []string{v}
		case *syntax.SglQuoted:
			v := x.Value
			if x.Dollar {
				if dv, ok := ansiC(v); ok {
					v = dv
				} else {
					v = Wildcard
				}
			}
			opts = []string{v}
		case *syntax.DblQuoted:
			opts = p.parts(x.Parts, true, []string{""})
		case *syntax.ParamExp:
			opts = p.param(x, quoted)
		case *syntax.CmdSubst:
			opts = p.echoed(x)
		default:
			opts = []string{Wildcard}
		}
		alts = cross(alts, opts)
	}
	return alts
}

// cross is every alt followed by every opt, or each alt followed by a
// Wildcard past maxWordPatterns. A single alt (the word's first fragment)
// makes no product, so its opts are kept as they are.
func cross(alts, opts []string) []string {
	if len(alts) > 1 && len(alts)*len(opts) > maxWordPatterns {
		opts = []string{Wildcard}
	}
	out := make([]string, 0, len(alts)*len(opts))
	for _, a := range alts {
		for _, o := range opts {
			out = append(out, a+o)
		}
	}
	return out
}

// commandPaths are the paths zsh's =name may stand for: name in each
// directory of this process's PATH and of a PATH the command assigns (each
// directory read as a word), and in a directory not known, since the shell
// that runs the command may search another PATH. Past maxBraceWords
// directories, only the unknown one is kept.
func (p patterner) commandPaths(name string) []string {
	var dirs []string
	add := func(dir string) {
		if dir == "" {
			dir = "." // an empty PATH entry is the working directory
		}
		dirs = append(dirs, strings.TrimSuffix(dir, "/"))
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		add(dir)
	}
	for _, v := range p.vars {
		if v.Name != "PATH" {
			continue
		}
		for _, dir := range strings.Split(v.Value, ":") {
			switch {
			case v.Literal:
				add(dir)
			case dir == "$PATH" || dir == "${PATH}":
			default:
				for _, d := range patternsOf(dir, p.vars, p.home, p.depth+1) {
					add(d)
				}
			}
		}
	}
	out := []string{pathStart + Wildcard + "/" + name + pathEnd}
	if len(dirs) >= maxBraceWords {
		return out
	}
	for _, dir := range dirs {
		out = append(out, pathStart+dir+"/"+name+pathEnd)
	}
	return out
}

// param is the values of a plain $NAME or ${NAME}: HOME's, or those the
// command assigns NAME. A default or alternate (${NAME:-word},
// ${NAME:=word}, ${NAME:+word} and their forms without the colon) is also
// its word, read as a word of its own: unquoted, zsh replaces a word=name
// there with a command's path as it does anywhere else. It does so in a
// pattern replacement's word too (${NAME/pattern/=name}).
func (p patterner) param(x *syntax.ParamExp, quoted bool) []string {
	if x.Param != nil && x.Exp != nil {
		switch x.Exp.Op {
		case syntax.DefaultUnset, syntax.DefaultUnsetOrNull, syntax.AssignUnset, syntax.AssignUnsetOrNull,
			syntax.AlternateUnset, syntax.AlternateUnsetOrNull:
			out := []string{""} // ${NAME:+word} is nothing when NAME is unset
			if x.Exp.Op != syntax.AlternateUnset && x.Exp.Op != syntax.AlternateUnsetOrNull {
				plain := *x
				plain.Exp = nil
				out = p.param(&plain, quoted)
			}
			word := []string{""}
			if x.Exp.Word != nil {
				word = p.parts(x.Exp.Word.Parts, quoted, word)
			}
			if out = append(out, word...); len(out) > maxUnionPatterns {
				return []string{Wildcard}
			}
			return out
		}
	}
	if x.Param == nil || x.Excl || x.Length || x.Width || x.IsSet || x.NestedParam != nil {
		return []string{Wildcard}
	}
	values := p.values(x.Param.Value)
	if x.Exp == nil && x.Index == nil && x.Slice == nil && x.Repl == nil && len(x.Modifiers) == 0 {
		if len(values) == 0 || len(values) > maxUnionPatterns {
			return []string{Wildcard}
		}
		return values
	}
	// An operator, subscript, slice, replacement or modifier changes the
	// value in a way not read here, so it is unknown; but a path zsh's
	// =name put in it may come through whole (${x%.z}, ${x:0}, ${x/q/r}).
	out := []string{Wildcard}
	for _, v := range values {
		out = append(out, keptPaths(v)...)
	}
	if x.Repl != nil && x.Repl.With != nil {
		// The replacement may land anywhere in the value: an =name word, or
		// a path one in it puts there (${x/a/${y:-=name}}).
		equals := !quoted && zshEqualsWord(x.Repl.With)
		for _, w := range p.parts(x.Repl.With.Parts, quoted, []string{""}) {
			if equals {
				out = append(out, Wildcard+w+Wildcard)
			} else {
				out = append(out, keptPaths(w)...)
			}
		}
	}
	slices.Sort(out)
	if out = slices.Compact(out); len(out) > maxUnionPatterns {
		return []string{Wildcard}
	}
	return out
}

// values are the values the command gives the variable name, each read as
// a word when it is not literal; HOME's is home when the command gives it
// none. In an assignment's value zsh also reads an =name after each :
// (x=a:=name is a:<path>), so a value with one stands for that path too.
func (p patterner) values(name string) []string {
	var out []string
	for _, v := range p.vars {
		if v.Name != name {
			continue
		}
		for _, after := range strings.Split(v.Value, ":=")[1:] {
			if end := strings.IndexAny(after, ":/'\"$`{}()"); end >= 0 {
				after = after[:end]
			}
			if after != "" {
				for _, path := range p.commandPaths(after) {
					out = append(out, Wildcard+path+Wildcard)
				}
			}
		}
		if v.Literal {
			out = append(out, v.Value)
			continue
		}
		out = append(out, patternsOf(v.Value, p.vars, p.home, p.depth+1)...)
	}
	if len(out) == 0 && name == "HOME" && p.home != "" {
		out = []string{p.home}
	}
	return out
}

// keptPaths are the =name paths marked in the pattern v (commandPaths),
// each amid text that is not known, as an operator may leave it.
func keptPaths(v string) []string {
	var out []string
	for {
		i := strings.Index(v, pathStart)
		if i < 0 {
			return out
		}
		j := strings.Index(v[i:], pathEnd)
		if j < 0 {
			return out
		}
		out = append(out, Wildcard+v[i:i+j+len(pathEnd)]+Wildcard)
		v = v[i+j+len(pathEnd):]
	}
}

// echoed is the output of a substitution that is one echo of words (no
// option), with the trailing newline the substitution drops.
func (p patterner) echoed(x *syntax.CmdSubst) []string {
	if len(x.Stmts) != 1 || len(x.Stmts[0].Redirs) > 0 {
		return []string{Wildcard}
	}
	ce, ok := x.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(ce.Assigns) > 0 || len(ce.Args) < 2 {
		return []string{Wildcard}
	}
	if name, lit := plainWord(ce.Args[0]); !lit || name != "echo" {
		return []string{Wildcard}
	}
	alts := []string{""}
	for k, arg := range ce.Args[1:] {
		if k > 0 {
			alts = cross(alts, []string{" "})
		}
		alts = p.parts(arg.Parts, false, alts)
	}
	for _, a := range alts {
		if first, _, _ := strings.Cut(a, " "); strings.HasPrefix(first, "-") {
			return []string{Wildcard} // an option of echo's, not a word it prints
		}
	}
	return alts
}
