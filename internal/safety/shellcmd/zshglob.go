package shellcmd

import (
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// zshQualifier is a zsh glob qualifier group that only selects or orders
// the files a word names: (N) for no error when nothing matches, a file
// type such as (.) or (/), a permission such as (r) or (x), D for dot
// files, ^ and - to negate or follow links, and o or O with a sort key such
// as (om). A group with anything else (an e:...: or +func that runs code, a
// :modifier that rewrites the name, [n] subscripts, sizes, times or owners)
// is not one.
var zshQualifier = regexp.MustCompile(`^\((?:[ND./@=p*%rwxRWXAIEsStF^-]|[oO][nLlamcdN])+\)$`)

// zshGlobQualified reads a command that Bash cannot parse only because a
// word ends in a zsh glob qualifier, as in `ls -d ~/models(N)`. The command
// line an agent runs is run by the user's shell, which may be zsh; Bash
// would refuse the line as a syntax error and run nothing. A qualifier group
// that closes a word (zshQualifier) only selects or orders what the word
// names, so the word with the group removed names every file it can.
//
// The groups are read with zsh's grammar and blanked in place, so every
// offset in the result still points into cmd; the line is then read as
// Bash. Only a command whose every call only reads is accepted: removing a
// group that leaves nothing (N) shifts the words after it, which can change
// what a writing program writes, never what a reading one writes. A nested
// script (bash -c '...') is quoted text, never zsh's to read, and is left as
// it is. Any other parse or a group that is not a plain qualifier leaves
// ok false.
func zshGlobQualified(cmd, cwd, home string) (Parsed, bool) {
	f, err := parseSyntax(cmd, syntax.LangZsh)
	if err != nil {
		return Parsed{}, false
	}
	blanked := []byte(cmd)
	found, valid := false, true
	syntax.Walk(f, func(n syntax.Node) bool {
		w, ok := n.(*syntax.Word)
		if !ok || !valid {
			return valid
		}
		for i, part := range w.Parts {
			l, ok := part.(*syntax.Lit)
			if !ok || !strings.HasPrefix(l.Value, "(") {
				continue
			}
			start, end := int(l.Pos().Offset()), int(l.End().Offset())
			if i == 0 || i != len(w.Parts)-1 || !zshQualifier.MatchString(l.Value) ||
				start < 0 || end > len(cmd) || cmd[start:end] != l.Value {
				valid = false
				return false
			}
			for k := start; k < end; k++ {
				blanked[k] = ' '
			}
			found = true
		}
		return true
	})
	if !found || !valid {
		return Parsed{}, false
	}
	p := parse(string(blanked), cwd, home)
	if p.Unavailable || Effect(p).Kind != EffectReadsOnly {
		return Parsed{}, false
	}
	return p, true
}

// zshClobbers are the operators zsh ends with an optional ! (>! is >|, >&! is
// &>|), each with the one that writes the same file in the grammar Parse
// reads.
var zshClobbers = map[syntax.RedirOperator]syntax.RedirOperator{
	syntax.RdrOut: syntax.RdrClob,
	syntax.AppOut: syntax.AppOut,
	syntax.DplOut: syntax.RdrAll,
	syntax.RdrAll: syntax.RdrAll,
	syntax.AppAll: syntax.AppAll,
}

// withZshClobbers is redirs, those of a command with the words args, with the file zsh writes added after
// each that zsh reads with a ! in its operator. Bash takes that ! for the start
// of the file's name: `echo y >! f` writes ! in Bash and f in zsh. The command
// line may run in either, so it has both redirects. Only an unquoted ! that
// touches the operator is part of it, and the file is the rest of that word or
// the word after it.
func withZshClobbers(args []*syntax.Word, redirs []*syntax.Redirect, st *state) []*syntax.Redirect {
	if st.notZsh {
		return redirs
	}
	var out []*syntax.Redirect
	for i, r := range redirs {
		if out != nil {
			out = append(out, r)
		}
		op, clobbers := zshClobbers[r.Op]
		if !clobbers || r.Word == nil || len(r.Word.Parts) == 0 {
			continue
		}
		bang, ok := r.Word.Parts[0].(*syntax.Lit)
		if !ok || !strings.HasPrefix(bang.Value, "!") || bang.Pos().Offset() != r.OpPos.Offset()+uint(len(r.Op.String())) {
			continue
		}
		var file *syntax.Word
		if len(r.Word.Parts) > 1 || bang.Value != "!" {
			rest := *bang
			rest.Value = bang.Value[1:]
			file = &syntax.Word{Parts: append([]syntax.WordPart{&rest}, r.Word.Parts[1:]...)}
		} else if k := slices.IndexFunc(args, func(a *syntax.Word) bool { return a.Pos().After(r.Word.Pos()) }); k >= 0 {
			file = args[k]
		} else {
			continue // zsh refuses an operator with no file
		}
		if out == nil {
			out = slices.Clone(redirs[:i+1])
		}
		out = append(out, &syntax.Redirect{OpPos: r.OpPos, Op: op, N: r.N, Word: file})
	}
	if out == nil {
		return redirs
	}
	return out
}
