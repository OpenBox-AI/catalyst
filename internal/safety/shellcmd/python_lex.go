package shellcmd

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// pyTokKind is a Python token's kind, as far as readPython needs one.
type pyTokKind uint8

const (
	pyName pyTokKind = iota
	pyStr
	pyNum
	pyOp
	pyNewline
)

// pyTok is one token. A string's val is its value when literal is set (a
// plain or byte string with no formatting); an f-string or a t-string is
// not literal, and the code of its replacement fields follows it, in
// parentheses, as tokens of their own.
type pyTok struct {
	kind    pyTokKind
	val     string
	literal bool
}

func (t pyTok) is(k pyTokKind, v string) bool { return t.kind == k && t.val == v }

// pyOps are the operators of more than one character, longest first.
var pyOps = []string{"**=", "//=", ">>=", "<<=", "...", "->", ":=", "**", "//", "<<", ">>", "<=", ">=", "==", "!=",
	"+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "@="}

// lexPython splits code into tokens; ok is false for text it cannot split
// (an unterminated string), which leaves the program unreadable. A line
// break inside brackets joins the lines, as Python's does: it is no token.
func lexPython(code string) ([]pyTok, bool) {
	toks, ok, _ := lexPythonCode(code)
	return toks, ok
}

// neverCompiles reports a program Python refuses before it runs any of it:
// a plain string (no f or t prefix) left open at the end of its line or of
// the program, with no formatted string before it whose reading could have
// set the lexer's place apart from Python's. Python compiles a -c program
// or a script read from its input whole before it runs a statement, so such
// a program runs nothing.
func neverCompiles(code string) bool {
	_, ok, broken := lexPythonCode(code)
	return !ok && broken
}

// lexPythonCode is lexPython that also tells, when it fails, whether the
// failure is a plain string left open with only plain strings before it
// (neverCompiles).
func lexPythonCode(code string) (out []pyTok, ok, broken bool) {
	// CPython reads \r\n and a lone \r as \n before it tokenizes (universal
	// newlines), so a backslash before either continues the line, in a string
	// as outside one.
	if strings.Contains(code, "\r") {
		code = strings.ReplaceAll(strings.ReplaceAll(code, "\r\n", "\n"), "\r", "\n")
	}
	depth := 0
	formatted := false
	for i := 0; i < len(code); {
		ch := code[i]
		switch {
		case ch == '\n':
			if depth <= 0 {
				out = append(out, pyTok{kind: pyNewline})
			}
			i++
		case ch == ' ' || ch == '\t' || ch == '\r' || ch == '\f':
			i++
		case ch == '\\' && i+1 < len(code) && (code[i+1] == '\n' || code[i+1] == '\r'):
			i += 2
		case ch == '#':
			for i < len(code) && code[i] != '\n' {
				i++
			}
		case ch == '\'' || ch == '"':
			toks, n, ok := lexString(code[i:], "")
			if !ok {
				return nil, false, !formatted
			}
			out = append(out, toks...)
			i += n
		case isNameStart(code, i):
			j := i
			for j < len(code) && isNameChar(code, j) {
				_, size := utf8.DecodeRuneInString(code[j:])
				j += size
			}
			word := code[i:j]
			if j < len(code) && (code[j] == '\'' || code[j] == '"') && isStringPrefix(word) {
				prefix := strings.ToLower(word)
				toks, n, ok := lexString(code[j:], prefix)
				if !ok {
					return nil, false, !formatted && !formatPrefix(prefix)
				}
				formatted = formatted || formatPrefix(prefix)
				out = append(out, toks...)
				i = j + n
				continue
			}
			out = append(out, pyTok{kind: pyName, val: word})
			i = j
		case ch >= '0' && ch <= '9' || ch == '.' && i+1 < len(code) && code[i+1] >= '0' && code[i+1] <= '9':
			j := i
			for j < len(code) && (isNameChar(code, j) || code[j] == '.') {
				j++
			}
			out = append(out, pyTok{kind: pyNum, val: code[i:j]})
			i = j
		default:
			op := string(ch)
			for _, o := range pyOps {
				if strings.HasPrefix(code[i:], o) {
					op = o
					break
				}
			}
			if ch >= utf8.RuneSelf {
				_, size := utf8.DecodeRuneInString(code[i:])
				op = code[i : i+size]
			}
			switch {
			case len(op) == 1 && strings.Contains("([{", op):
				depth++
			case len(op) == 1 && strings.Contains(")]}", op):
				depth--
			}
			out = append(out, pyTok{kind: pyOp, val: op})
			i += len(op)
		}
	}
	return out, true, false
}

func isNameStart(s string, i int) bool {
	r, _ := utf8.DecodeRuneInString(s[i:])
	return r == '_' || unicode.IsLetter(r)
}

func isNameChar(s string, i int) bool {
	r, _ := utf8.DecodeRuneInString(s[i:])
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isStringPrefix(w string) bool {
	switch strings.ToLower(w) {
	case "r", "b", "u", "f", "br", "rb", "fr", "rf", "t", "tr", "rt":
		return true
	}
	return false
}

// formatPrefix reports a string prefix whose replacement fields are code
// Python runs: an f-string, or a template string (t-string, Python 3.14),
// whose fields are evaluated as it is built.
func formatPrefix(prefix string) bool {
	return strings.ContainsAny(prefix, "ft")
}

// lexString reads the string starting at s[0] (a quote) with the given
// prefix and returns its tokens and its length.
func lexString(s, prefix string) ([]pyTok, int, bool) {
	q := s[:1]
	if strings.HasPrefix(s, q+q+q) {
		q = q + q + q
	}
	raw := strings.Contains(prefix, "r")
	format := formatPrefix(prefix)
	var val strings.Builder
	var fields []pyTok
	i := len(q)
	for i < len(s) {
		switch {
		case strings.HasPrefix(s[i:], q):
			tok := pyTok{kind: pyStr, val: val.String(), literal: !format}
			out := []pyTok{tok}
			if format {
				out = append(out, pyTok{kind: pyOp, val: "("})
				out = append(out, fields...)
				out = append(out, pyTok{kind: pyOp, val: ")"})
			}
			return out, i + len(q), true
		case len(q) == 1 && s[i] == '\n':
			return nil, 0, false
		case s[i] == '\\' && i+1 < len(s):
			if raw {
				val.WriteString(s[i : i+2])
			} else {
				val.WriteString(unescape(s[i+1]))
			}
			i += 2
		case format && s[i] == '{' && i+1 < len(s) && s[i+1] == '{', format && s[i] == '}' && i+1 < len(s) && s[i+1] == '}':
			val.WriteByte(s[i])
			i += 2
		case format && s[i] == '{':
			end, ok := fieldEnd(s, i, q)
			if !ok {
				return nil, 0, false
			}
			inner, ok := lexPython(s[i+1 : end])
			if !ok {
				return nil, 0, false
			}
			fields = append(fields, pyTok{kind: pyOp, val: "("})
			fields = append(fields, inner...)
			fields = append(fields, pyTok{kind: pyOp, val: ")"}, pyTok{kind: pyOp, val: ","})
			i = end + 1
		default:
			val.WriteByte(s[i])
			i++
		}
	}
	return nil, 0, false
}

// fieldEnd is the index of the } that closes the replacement field opened
// at s[open], skipping nested brackets and strings.
func fieldEnd(s string, open int, q string) (int, bool) {
	depth := 0
	for i := open; i < len(s); i++ {
		switch c := s[i]; {
		case strings.HasPrefix(s[i:], q):
			return 0, false
		case c == '{' || c == '(' || c == '[':
			depth++
		case c == '}' || c == ')' || c == ']':
			depth--
			if depth == 0 {
				return i, c == '}'
			}
		case c == '\'' || c == '"':
			_, n, ok := lexString(s[i:], "")
			if !ok {
				return 0, false
			}
			i += n - 1
		}
	}
	return 0, false
}

// unescape is the text a backslash escape stands for, as far as a path
// needs it; any other escape keeps its backslash.
func unescape(c byte) string {
	switch c {
	case 'n':
		return "\n"
	case 't':
		return "\t"
	case '\\', '\'', '"':
		return string(c)
	case '\n':
		return ""
	}
	return "\\" + string(c)
}
