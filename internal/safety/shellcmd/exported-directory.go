package shellcmd

import (
	"os"
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// CallsByDirectory enumerates each location a call's effects can reach.
// Preserve the original index for readers of pipes and heredocs. Readers
// that need a single certain Cwd still see it as unknown in Calls.
func (p Parsed) CallsByDirectory(yield func(int, Call) bool) {
	for i, c := range p.Calls {
		if len(c.possibleDirs) == 0 {
			if !yield(i, c) {
				return
			}
			continue
		}
		for _, dir := range c.possibleDirs {
			c.Cwd = dir
			if !yield(i, c) {
				return
			}
		}
	}
}

// exportedDirectory proves a single directory change in a straight-line
// script. Do this after the walk: the export must still invalidate ordinary
// locals and must never turn other arguments, homes or redirects literal.
func (w *walker) exportedDirectory(list []*syntax.Stmt) {
	if len(list) < 2 || len(list)-1 > len(w.calls) {
		return
	}
	decl, ok := list[0].Cmd.(*syntax.DeclClause)
	if !ok || decl.Variant.Value != "export" || list[0].Background || list[0].Coprocess || len(list[0].Redirs) != 0 {
		return
	}
	var dirs []string
	index, start, guardedEnd := 0, 0, 0
	var visit func(*syntax.Stmt, bool) bool
	visit = func(s *syntax.Stmt, pipeline bool) bool {
		if s.Background || s.Coprocess || s.Negated {
			return false
		}
		if bin, ok := s.Cmd.(*syntax.BinaryCmd); ok {
			if len(s.Redirs) != 0 {
				return false
			}
			switch bin.Op {
			case syntax.Pipe, syntax.PipeAll:
				return dirs != nil && visit(bin.X, true) && visit(bin.Y, true)
			case syntax.AndStmt:
				if pipeline || dirs != nil || !visit(bin.X, false) || dirs == nil || !visit(bin.Y, false) {
					return false
				}
				guardedEnd = index
				return true
			}
			return false
		}
		ce, ok := s.Cmd.(*syntax.CallExpr)
		if !ok || len(ce.Assigns) != 0 || len(ce.Args) == 0 || index >= len(w.calls) {
			return false
		}
		c := w.calls[index]
		index++
		if c.DirectNameEnd == 0 || c.DirectNameStart != int(ce.Args[0].Pos().Offset()) || len(c.Wrappers) != 0 {
			return false
		}
		if c.Name == "cd" {
			if dirs != nil || ce.Args[0].Lit() != "cd" || len(ce.Args) != 2 || len(c.Redirects) != 0 || !filepath.IsAbs(c.Cwd) {
				return false
			}
			dir := exportedOperand(decl, ce.Args[1])
			if dir == "" {
				return false
			}
			start = index
			dirs = []string{dir}
			if dir != c.Cwd {
				dirs = append(dirs, c.Cwd)
			}
			return true
		}
		// In addition to -v, Bash printf can assign through %n.
		mutates := statefulBuiltin(c.Name)
		if c.Name == "printf" {
			mutates = len(c.Argv) > 1 && (printfAssigns(c.Argv[1], c.Literal) ||
				dirs == nil && strings.Contains(c.Argv[1], "%") && strings.Contains(c.Argv[1], "n"))
		}
		if !c.Literal || mutates || c.Name == "pushd" || c.Name == "popd" {
			return false
		}
		if dirs == nil {
			return ReadsOnly(*c) && len(c.Redirects) == 0
		}
		return c.Cwd == "" && (!pipeline || ReadsOnly(*c))
	}
	for _, stmt := range list[1:] {
		if !visit(stmt, false) {
			return
		}
	}
	if dirs == nil || index != len(w.calls) {
		return
	}
	for i := start; i < index; i++ {
		w.calls[i].possibleDirs = dirs
		// Only the immediate right side of && depends on success.
		if i < guardedEnd {
			w.calls[i].possibleDirs = dirs[:1]
		}
	}
}

// Require a quoted, unmodified reference and a plain absolute assignment.
// A sibling PATH may read HOME and PATH but cannot run code or set a name.
func exportedOperand(decl *syntax.DeclClause, word *syntax.Word) string {
	if len(word.Parts) != 1 {
		return ""
	}
	q, ok := word.Parts[0].(*syntax.DblQuoted)
	if !ok || len(q.Parts) != 1 {
		return ""
	}
	param, ok := q.Parts[0].(*syntax.ParamExp)
	if !ok || param.Param == nil {
		return ""
	}
	name := param.Param.Value
	if v := printWord(word); v != `"$`+name+`"` && v != `"${`+name+`}"` {
		return ""
	}
	var dir string
	for _, a := range decl.Args {
		if a.Name == nil || a.Naked || a.Append || a.Index != nil || a.Array != nil || a.Value == nil {
			return ""
		}
		if a.Name.Value == "PATH" {
			if !simplePathAssignment(a.Value) {
				return ""
			}
			continue
		}
		if a.Name.Value != name || dir != "" {
			return ""
		}
		value, ok := plainWord(a.Value)
		if !ok || strings.ContainsAny(value, "*?[]{}~") || zshColonEquals(a.Value, &state{}) {
			return ""
		}
		// Reuse the ordinary assignment exclusions for computed parameters.
		var local state
		var reader walker
		reader.localAssign(a, &local)
		if local.locals[name] != value {
			return ""
		}
		dir = filepath.FromSlash(value)
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || strings.HasPrefix(filepath.ToSlash(dir), "//") {
		return ""
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil || canonical != dir {
		return ""
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

// Only literal text and simple variable references can accompany the
// directory. In particular PATH=$(...) and parameter assignment are not inert.
func simplePathAssignment(word *syntax.Word) bool {
	valid := true
	syntax.Walk(word, func(n syntax.Node) bool {
		if !valid {
			return false
		}
		switch x := n.(type) {
		case *syntax.ParamExp:
			switch printWord(&syntax.Word{Parts: []syntax.WordPart{x}}) {
			case "$PATH", "${PATH}", "$HOME", "${HOME}":
			default:
				valid = false
			}
			return false
		case *syntax.Word, *syntax.DblQuoted, *syntax.SglQuoted, *syntax.Lit, nil:
		default:
			valid = false
		}
		return valid
	})
	return valid
}
