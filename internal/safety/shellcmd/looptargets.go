package shellcmd

import (
	"maps"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// loopWords is the variable of a for loop and the words it takes, when
// every pass of the loop's body reads the variable as that pass's word:
// the loop names its words (for NAME in a b), each a plain literal with no
// slash, NUL, glob, brace or expansion (a zsh =name word, which zsh turns
// into a command's path, included unless notZsh says no zsh runs the loop),
// and nothing can set the variable while the body runs. mutable reports a script that can change shell state
// out of sight (a function, a trap, a declaration, a builtin other than
// echo, cd or pwd, a computed command name; mayMutateShell): a function or
// trap may assign the variable, and a declaration may give it an attribute
// that rewrites its value. The body itself must not assign it, run
// arithmetic or a self-assigning expansion, or change directory, which
// would move a relative target between passes.
func loopWords(fc *syntax.ForClause, mutable, notZsh bool) (string, []string, bool) {
	it, ok := fc.Loop.(*syntax.WordIter)
	if !ok || fc.Select || mutable || !it.InPos.IsValid() || len(it.Items) == 0 || len(it.Items) > maxBraceWords {
		return "", nil, false
	}
	words := make([]string, 0, len(it.Items))
	for _, item := range it.Items {
		v, ok := plainWord(item)
		if !ok || strings.ContainsAny(v, "/\x00*?[]{}") || (!notZsh && zshEqualsWord(item)) {
			return "", nil, false
		}
		words = append(words, v)
	}
	name := it.Name.Value
	for _, s := range fc.Do {
		if mutatingExpansion(s) || bodyMayReassign(s, name) {
			return "", nil, false
		}
	}
	return name, words, true
}

// bodyMayReassign reports a loop body that may assign name or change the
// working directory: an assignment to it (a prefix assignment included), an
// inner loop over it, any arithmetic that assigns (a C-style loop), or a cd.
func bodyMayReassign(body syntax.Node, name string) bool {
	found := false
	syntax.Walk(body, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.Assign:
			found = x.Name != nil && x.Name.Value == name
		case *syntax.WordIter:
			found = x.Name != nil && x.Name.Value == name
		case *syntax.CStyleLoop:
			found = true
		case *syntax.BinaryArithm:
			found = arithAssigns(x.Op)
		case *syntax.UnaryArithm:
			found = x.Op == syntax.Inc || x.Op == syntax.Dec
		case *syntax.CallExpr:
			found = len(x.Args) > 0 && x.Args[0].Lit() == "cd"
		}
		return !found
	})
	return found
}

// withLoop is the loop variables of an enclosing scope with name bound to
// words. The map is never changed in place: states share it.
func withLoop(outer map[string][]string, name string, words []string) map[string][]string {
	m := maps.Clone(outer)
	if m == nil {
		m = make(map[string][]string, 1)
	}
	m[name] = words
	return m
}

// loopTargets is Redirect.LoopTargets for a redirect word whose value is
// not literal: the word read once per combination of the enclosing loops'
// words for the loop variables it names, or nil unless every reading is a
// literal with no glob. A word with a substitution or arithmetic is not
// read again, since reading it runs code.
func (w *walker) loopTargets(word *syntax.Word, st *state, mode wordMode) []string {
	var names []string
	runs := false
	syntax.Walk(word, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst, *syntax.ArithmExp:
			runs = true
		case *syntax.ParamExp:
			if x.Param != nil && st.loop[x.Param.Value] != nil && !slices.Contains(names, x.Param.Value) {
				names = append(names, x.Param.Value)
			}
		}
		return !runs
	})
	if runs || len(names) == 0 {
		return nil
	}
	total := 1
	for _, n := range names {
		total *= len(st.loop[n])
		if total > maxBraceWords {
			return nil
		}
	}
	out := make([]string, 0, total)
	for i := range total {
		s := st.copy()
		if s.locals == nil {
			s.locals = make(map[string]string, len(names))
		}
		k := i
		for _, n := range names {
			words := st.loop[n]
			s.locals[n] = words[k%len(words)]
			k /= len(words)
		}
		v, lit, _, globAt := w.wordValueGlob(word, s, mode)
		if !lit || globAt >= 0 {
			return nil
		}
		out = append(out, v)
	}
	return out
}
