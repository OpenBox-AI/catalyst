package rules

import (
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// maxVarText bounds the text of one variable, so that a value built from
// itself cannot grow without a limit.
const maxVarText = 64 << 10

// shellVars are the variables that one command line sets to text it shows. A
// nil value reads a word as it was written.
type shellVars map[string]string

func (v shellVars) set(name, value string, more bool) {
	if more {
		value = v[name] + value
	}
	if len(value) > maxVarText {
		value = ""
	}
	v[name] = value
}

func (v shellVars) assign(assigns []*syntax.Assign) {
	for _, a := range assigns {
		if a.Name != nil && !a.Naked {
			v.set(a.Name.Value, wordText(a.Value, v), a.Append)
		}
	}
}

// hereDocument is the text of a here-document. The shell reads its backslashes
// and variables only when no part of the delimiter is quoted.
func (v shellVars) hereDocument(r *syntax.Redirect) string {
	if r.Hdoc == nil {
		return ""
	}
	quoted := strings.ContainsAny(renderSyntaxNode(r.Word), `'"\`)
	var b strings.Builder
	for _, p := range r.Hdoc.Parts {
		lit, ok := p.(*syntax.Lit)
		switch {
		case !ok:
			b.WriteString(v.text(p))
		case quoted:
			b.WriteString(lit.Value)
		default:
			b.WriteString(hereDocumentEscapes.Replace(lit.Value))
		}
	}
	return b.String()
}

var hereDocumentEscapes = strings.NewReplacer(`\\`, `\`, `\$`, "$", "\\`", "`", "\\\n", "")

// loop gives the name every word that the loop goes over.
func (v shellVars) loop(l *syntax.WordIter) {
	var words []string
	for _, w := range l.Items {
		words = append(words, wordText(w, v))
	}
	v.set(l.Name.Value, strings.Join(words, " "), false)
}

// text is the text of a part of a word that the shell builds.
func (v shellVars) text(n syntax.Node) string {
	written := renderSyntaxNode(n)
	if v == nil {
		return written
	}
	switch x := n.(type) {
	case *syntax.ParamExp:
		if value, ok := v.value(x); ok {
			return value
		}
	case *syntax.CmdSubst:
		if len(x.Stmts) > 0 && endsInDigest(x.Stmts[len(x.Stmts)-1]) {
			return ""
		}
		syntax.Walk(x, func(sub syntax.Node) bool {
			if p, ok := sub.(*syntax.ParamExp); ok {
				if value, ok := v.value(p); ok && len(written) < maxVarText {
					written += " " + value
				}
			}
			return true
		})
	}
	return written
}

// value is what an expansion gives when it keeps the variable's text. A
// length, a slice or a replacement does not.
func (v shellVars) value(p *syntax.ParamExp) (string, bool) {
	if p.Param == nil || p.Excl || p.Length || p.Width || p.IsSet || p.Index != nil || p.Slice != nil || p.Repl != nil {
		return "", false
	}
	value, ok := v[p.Param.Value]
	return value, ok
}

var rePSVariable = regexp.MustCompile(`\$(?:\{([A-Za-z_][\w:]*)\}|([A-Za-z_][\w:]*))`)

// expandPS replaces each variable in PowerShell text that has a known value.
func (v shellVars) expandPS(text string) string {
	if len(v) == 0 || !strings.Contains(text, "$") {
		return text
	}
	out := rePSVariable.ReplaceAllStringFunc(text, func(m string) string {
		if value, ok := v[strings.ToLower(strings.Trim(m, "${}"))]; ok {
			return value
		}
		return m
	})
	if len(out) > maxVarText {
		return text
	}
	return out
}

// digestPrograms print a digest or a count of what they read, never the text.
var digestPrograms = []string{"sha256sum", "sha512sum", "sha1sum", "shasum", "md5sum", "md5", "cksum", "wc"}

func endsInDigest(s *syntax.Stmt) bool {
	for {
		b, ok := s.Cmd.(*syntax.BinaryCmd)
		if !ok || b.Op != syntax.Pipe {
			break
		}
		s = b.Y
	}
	call, ok := s.Cmd.(*syntax.CallExpr)
	return ok && len(call.Args) > 0 && slices.Contains(digestPrograms, normProgName(wordPlainText(call.Args[0])))
}
