package shellcmd

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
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
// plain or byte string with no formatting and no escape unescape leaves as
// it is); an f-string or a t-string is not literal, and the code of its
// replacement fields follows it, in parentheses, as tokens of their own, each
// the argument of the format call that turns its value into text.
type pyTok struct {
	kind    pyTokKind
	val     string
	literal bool
}

func (t pyTok) is(k pyTokKind, v string) bool { return t.kind == k && t.val == v }

// pyOps are the operators of more than one character, longest first.
var pyOps = []string{"**=", "//=", ">>=", "<<=", "...", "->", ":=", "**", "//", "<<", ">>", "<=", ">=", "==", "!=",
	"+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "@="}

var (
	// pyCoding is a comment that declares the source's encoding, which Python
	// takes from the first two lines.
	pyCoding = regexp.MustCompile(`^[ \t\f]*#.*?coding[:=][ \t]*([-_.A-Za-z0-9]+)`)
	// pyNumber is a number, or its part before an exponent's sign. Python
	// also ends one at a keyword that touches it (1if x), which this lexer
	// would lose.
	pyNumber = regexp.MustCompile(`^(?:0[xX][0-9a-fA-F_]+|0[oObB][0-7_]+|[0-9_.]+(?:[eE][0-9_]*)?[jJ]?)$`)
)

// foreignEncoding reports code that declares an encoding under which its bytes
// may be other text than they seem: any but UTF-8 and ASCII.
func foreignEncoding(code string) bool {
	for n, line := range strings.SplitN(code, "\n", 3) {
		if m := pyCoding.FindStringSubmatch(line); n < 2 && m != nil {
			switch strings.ReplaceAll(strings.ToLower(m[1]), "_", "-") {
			case "utf-8", "utf8", "ascii", "us-ascii":
			default:
				return true
			}
		}
	}
	return false
}

// lexPython splits code into tokens; ok is false for text it cannot split
// (an unterminated string, an encoding it does not read, a name Python would
// fold into another), which leaves the program unreadable. A line
// break inside brackets joins the lines, as Python's does: it is no token.
func lexPython(code string) ([]pyTok, bool) {
	toks, ok, _ := lexPythonCode(code)
	return toks, ok
}

// neverCompiles reports a program Python refuses before it runs any of it:
// a plain string (no f or t prefix) left open at the end of its line or of
// the program, or a character no code can hold (neverInCode), with no formatted string before it whose reading could have
// set the lexer's place apart from Python's. Python compiles a -c program
// or a script read from its input whole before it runs a statement, so such
// a program runs nothing.
func neverCompiles(code string) bool {
	_, ok, broken := lexPythonCode(code)
	return !ok && broken
}

// lexPythonCode is lexPython that also tells, when it fails, whether the
// failure is a plain string left open, or a character no code can hold, with
// only plain strings before it (neverCompiles).
func lexPythonCode(code string) (out []pyTok, ok, broken bool) {
	// CPython reads \r\n and a lone \r as \n before it tokenizes (universal
	// newlines), so a backslash before either continues the line, in a string
	// as outside one.
	if strings.Contains(code, "\r") {
		code = strings.ReplaceAll(strings.ReplaceAll(code, "\r\n", "\n"), "\r", "\n")
	}
	if foreignEncoding(code) {
		return nil, false, false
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
			if !norm.NFKC.IsNormalString(word) {
				return nil, false, false
			}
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
			if !pyNumber.MatchString(code[i:j]) {
				return nil, false, false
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
				return nil, false, !formatted && neverInCode(code, i)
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

// neverInCode reports a character at i that Python refuses outside a string or
// a comment: a sign or a space that is not ASCII and can be no part of a name.
// A byte order mark, which may start the program, is neither.
func neverInCode(s string, i int) bool {
	r, size := utf8.DecodeRuneInString(s[i:])
	if size <= 1 || !unicode.In(r, unicode.P, unicode.S, unicode.Z) || unicode.In(r, unicode.Pc, unicode.Other_ID_Start) {
		return false
	}
	last, _ := utf8.DecodeLastRuneInString(s[:i])
	return !unicode.Is(unicode.Other_ID_Continue, r) || last < utf8.RuneSelf && !isNameChar(string(last), 0)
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
	decoded := true
	i := len(q)
	for i < len(s) {
		switch {
		case strings.HasPrefix(s[i:], q):
			tok := pyTok{kind: pyStr, val: val.String(), literal: !format && decoded}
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
				decoded = decoded && strings.IndexByte("abfrvxuUN01234567", s[i+1]) < 0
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
			inner, ok := lexField(s[i+1:end], q)
			if !ok {
				return nil, 0, false
			}
			fields = append(fields, inner...)
			i = end + 1
		default:
			val.WriteByte(s[i])
			i++
		}
	}
	return nil, 0, false
}

// lexField reads a replacement field: its expression, then each field nested
// in its format. The letters of a conversion (!r) or a format (:>10s) are text,
// not names.
func lexField(field, q string) ([]pyTok, bool) {
	text, ok := fieldText(field)
	if !ok {
		return nil, false
	}
	code, ok := lexPython(field[:text])
	if !ok {
		return nil, false
	}
	out := []pyTok{{kind: pyName, val: "format"}, {kind: pyOp, val: "("}}
	out = append(append(out, code...), pyTok{kind: pyOp, val: ")"}, pyTok{kind: pyOp, val: ","})
	for i := text; i < len(field); i++ {
		if field[i] != '{' {
			continue
		}
		end, ok := fieldEnd(field, i, q)
		if !ok {
			return nil, false
		}
		nested, ok := lexField(field[i+1:end], q)
		if !ok {
			return nil, false
		}
		out = append(out, nested...)
		i = end
	}
	return out, true
}

// fieldText is where a replacement field's expression ends and its conversion
// or format starts, or the field's length. ok is false for a field with a
// comment, which may hold either sign.
func fieldText(field string) (at int, ok bool) {
	depth := 0
	for i := 0; i < len(field); i++ {
		switch c := field[i]; {
		case c == '#':
			return 0, false
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
		case c == '\'' || c == '"':
			_, n, ok := lexString(field[i:], "")
			if !ok {
				return 0, false
			}
			i += n - 1
		case depth == 0 && (c == ':' || c == '!' && !strings.HasPrefix(field[i:], "!=")):
			return i, true
		}
	}
	return len(field), true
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
