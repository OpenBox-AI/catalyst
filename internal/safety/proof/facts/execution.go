package facts

import (
	"strings"

	shellparse "github.com/openbox-ai/openbox-shift-left/internal/safety/proof/shell"
	"mvdan.cc/sh/v3/syntax"
)

// ExecutionText is for matching executable syntax only. Never substitute
// this view for the input of a content, disclosure or policy check.
func ExecutionText(source string) string {
	if source == "" || len(source) > 8192 || strings.ContainsAny(source, "\x00\r") {
		return source
	}
	line := source
	if strings.ContainsRune(source, '#') {
		// Only leading full-line comments. A comment inside an interpreter
		// argument, a continued line or an expanding document is not evidence.
		posix := withoutShellComments(source, syntax.LangPOSIX)
		if posix != source && posix == withoutShellComments(source, syntax.LangBash) {
			for {
				first, rest, ok := strings.Cut(line, "\n")
				if !ok || !strings.HasPrefix(strings.TrimLeft(first, " \t"), "#") || strings.TrimSpace(posix[:len(first)]) != "" || strings.Contains(first, "\\") {
					break
				}
				line = rest
				posix = posix[len(first)+1:]
			}
		}
	}
	if !strings.HasPrefix(line, "echo ") && !strings.HasPrefix(line, "cat ") {
		return line
	}
	file, err := shellparse.ParsePOSIXWithCommentsErr(line)
	if err != nil || !displaysOnly(file, line) {
		return line
	}
	bash, err := shellparse.ParseBashWithCommentsErr(line)
	if err != nil || !displaysOnly(bash, line) {
		return line
	}
	return ""
}

// A single direct consumer with no launcher, bindings, pipeline or later
// statement. Even quoted stdin is executable when the reader interprets it.
func displaysOnly(f *syntax.File, line string) bool {
	if len(f.Stmts) != 1 {
		return false
	}
	st := f.Stmts[0]
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || st.Background || st.Negated || len(call.Assigns) != 0 || len(call.Args) == 0 {
		return false
	}
	switch call.Args[0].Lit() {
	case "echo":
		if len(st.Redirs) != 0 || len(call.Args) < 2 {
			return false
		}
		for _, w := range call.Args[1:] {
			if len(w.Parts) != 1 {
				return false
			}
			q, ok := w.Parts[0].(*syntax.SglQuoted)
			if !ok || q.Dollar {
				return false
			}
		}
		return true
	case "cat":
		if len(call.Args) != 1 || len(st.Redirs) != 1 {
			return false
		}
		r := st.Redirs[0]
		if r.Op != syntax.Hdoc || r.N != nil || r.Hdoc == nil || len(r.Word.Parts) != 1 {
			return false
		}
		q, ok := r.Word.Parts[0].(*syntax.SglQuoted)
		if !ok || q.Dollar || q.Value == "" || strings.ContainsAny(q.Value, " \t\n") {
			return false
		}
		var cmd CommandFact
		out := newParseOutput(DialectPOSIX, 1)
		projectPOSIXLiteralHeredoc(r, &cmd, &out)
		return cmd.LiteralStdinComplete && !cmd.LiteralStdinAmbiguous && strings.HasSuffix(strings.TrimSuffix(line, "\n"), "\n"+q.Value)
	}
	return false
}
