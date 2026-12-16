package atr

import (
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// leadingInlineFlags is LEADING_INLINE_FLAGS in regex-dialect.ts: a leading
// flag group as rule authors write it, (?i), (?is), (?im), ...
var leadingInlineFlags = regexp.MustCompile(`^\(\?[imsx]+\)`)

// NormalizeRegex mirrors normalizeRegex in regex-dialect.ts: the leading inline
// flag group is stripped, never applied. Every condition matches
// case-insensitively whatever the author wrote, and a stripped s, m or x has no
// effect.
func NormalizeRegex(p string) string {
	return leadingInlineFlags.ReplaceAllString(p, "")
}

// needsUnicodeFlag mirrors needsUnicodeFlag in regex-dialect.ts: \u{...} and
// \p{...} need the RegExp u flag, and so does a literal astral character.
func needsUnicodeFlag(p string) bool {
	if strings.Contains(p, `\u{`) || strings.Contains(p, `\p{`) {
		return true
	}
	for _, r := range p {
		if r > 0xFFFF {
			return true
		}
	}
	return false
}

// jsWhitespace is the members of JavaScript's \s, which Go's \s (ASCII, no \v)
// and .NET's \s (Unicode, plus U+0085, minus U+FEFF) both differ from.
var jsWhitespace = []rune{
	'\t', '\n', '\v', '\f', '\r', ' ', 0x00A0, 0x1680,
	0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200A,
	0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF,
}

// lineTerminators are what JavaScript's . does not match without the s flag.
var lineTerminators = []rune{'\n', '\r', 0x2028, 0x2029}

// dialect is the target engine a JavaScript pattern is rewritten for.
type dialect int

const (
	dialectRE2 dialect = iota // Go regexp
	dialectNET                // dlclark/regexp2 (.NET syntax)
)

// errNotRE2 means the pattern is valid JavaScript but uses a construct Go's
// regexp cannot express (a lookaround, a backreference, ...); the pattern
// belongs in the regexp2 lane.
var errNotRE2 = errors.New("construct not expressible in RE2")

// jsSyntaxError means JavaScript's RegExp constructor rejects the pattern. The
// TypeScript engine's safeCompile then returns null and the condition never
// matches, so the port must not match it either.
type jsSyntaxError struct{ msg string }

func (e *jsSyntaxError) Error() string { return "JavaScript rejects the pattern: " + e.msg }

func jsErr(format string, a ...any) error { return &jsSyntaxError{msg: fmt.Sprintf(format, a...)} }

// rewriteJS rewrites a pattern written for JavaScript's RegExp (non-unicode
// mode unless unicode is set, the flags regexConditionSpec chooses) into the
// target dialect with the same meaning: . excludes the four line terminators,
// \s is JavaScript's whitespace set, identity escapes of letters are literals,
// a brace that is not a quantifier is a literal, $ is the end of input, and
// for .NET the ASCII \d, \w and \b of JavaScript. It is a token scanner that
// tracks escapes and classes, never a textual replace.
//
// It returns a *jsSyntaxError when JavaScript would reject the pattern and
// errNotRE2 when the target is RE2 and the pattern needs a backtracking engine.
func rewriteJS(p string, unicode bool, target dialect) (string, error) {
	s := &scanner{src: []rune(p), unicode: unicode, target: target, out: &strings.Builder{}}
	s.groups = countCaptureGroups(s.src)
	s.named = strings.Contains(p, "(?<") && hasNamedGroup(s.src)
	if err := s.alternation(0); err != nil {
		return "", err
	}
	if s.pos < len(s.src) {
		return "", jsErr("unmatched ) at %d", s.pos)
	}
	return s.out.String(), nil
}

// anyText stands in for a backreference or a lookaround when rewriting for
// the prefilter: it matches any text, the empty text included, so the
// rewritten pattern matches every text the original does, and no literal run
// joins across it.
const anyText = `(?:[\s\S]*)`

// rewriteForPrefilter rewrites a JavaScript pattern that needs a backtracking
// engine into an RE2 pattern that matches every text the original matches and
// possibly more. Its required literals are then required literals of the
// original. It fails where the RE2 rewrite fails for other reasons.
func rewriteForPrefilter(p string, unicode bool) (string, error) {
	out, _, err := prefilterRewrite(p, unicode)
	return out, err
}

// prefilterRewrite is rewriteForPrefilter that also returns the RE2 rewrite
// of every lookaround body, nested ones included (a nested lookaround or a
// backreference reads as anyText in its parent's body).
func prefilterRewrite(p string, unicode bool) (string, []string, error) {
	s := &scanner{src: []rune(p), unicode: unicode, target: dialectRE2, prefilter: true, out: &strings.Builder{}}
	s.groups = countCaptureGroups(s.src)
	s.named = strings.Contains(p, "(?<") && hasNamedGroup(s.src)
	if err := s.alternation(0); err != nil {
		return "", nil, err
	}
	if s.pos < len(s.src) {
		return "", nil, jsErr("unmatched ) at %d", s.pos)
	}
	return s.out.String(), s.lookarounds, nil
}

// lookaroundReach is how many runes a lookaround of the JavaScript pattern
// p can read from the position it is tried at: the widest lookaround body,
// 0 for a pattern without one, or -1 when a body is unbounded or p does not
// rewrite.
func lookaroundReach(p string, unicode bool) int {
	_, bodies, err := prefilterRewrite(p, unicode)
	if err != nil {
		return -1
	}
	reach := 0
	for _, body := range bodies {
		re, err := syntax.Parse(body, syntax.Perl)
		if err != nil {
			return -1
		}
		w := maxWidth(re)
		if w < 0 {
			return -1
		}
		reach = max(reach, w)
	}
	return reach
}

// maxWidth is the most runes a match of re can span, or -1 when unbounded.
func maxWidth(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpLiteral:
		return len(re.Rune)
	case syntax.OpCharClass, syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return 1
	case syntax.OpCapture, syntax.OpQuest:
		return maxWidth(re.Sub[0])
	case syntax.OpStar, syntax.OpPlus, syntax.OpRepeat:
		w := maxWidth(re.Sub[0])
		switch {
		case w == 0:
			return 0
		case w < 0 || re.Op != syntax.OpRepeat || re.Max < 0:
			return -1
		}
		return w * re.Max
	case syntax.OpConcat, syntax.OpAlternate:
		total := 0
		for _, sub := range re.Sub {
			w := maxWidth(sub)
			if w < 0 {
				return -1
			}
			if re.Op == syntax.OpConcat {
				total += w
			} else {
				total = max(total, w)
			}
		}
		return total
	}
	// Empty-width assertions and the empty match.
	return 0
}

// skipLookaround scans a lookaround's body (after its opening "(?=" and the
// like) and its closing parenthesis, discarding the rewrite, and writes
// anyText in its place. The body's rewrite is kept in s.lookarounds.
func (s *scanner) skipLookaround(depth int) error {
	keep := s.out
	s.out = &strings.Builder{}
	err := s.alternation(depth + 1)
	body := s.out.String()
	s.out = keep
	if err != nil {
		return err
	}
	s.lookarounds = append(s.lookarounds, body)
	if s.peek(0) != ')' {
		return jsErr("unterminated group")
	}
	s.pos++
	s.out.WriteString(anyText)
	return nil
}

type scanner struct {
	src     []rune
	pos     int
	unicode bool
	target  dialect
	groups  int
	named   bool
	out     *strings.Builder
	// prefilter rewrites for literal extraction only (rewriteForPrefilter):
	// the RE2 dialect, with each construct RE2 cannot express replaced by
	// one that matches at least as much.
	prefilter bool
	// lookarounds collects, in prefilter mode, each lookaround body's rewrite.
	lookarounds []string
	// classProp carries a property escape read inside a class to classAtom.
	classProp string
	// lastShort is the shorthand letter classAtom last read.
	lastShort rune
}

func (s *scanner) peek(off int) rune {
	if s.pos+off < len(s.src) {
		return s.src[s.pos+off]
	}
	return -1
}

func (s *scanner) eof() bool { return s.pos >= len(s.src) }

// alternation scans until an unmatched ')' at depth>0 or the end.
func (s *scanner) alternation(depth int) error {
	for !s.eof() {
		c := s.peek(0)
		switch c {
		case ')':
			if depth == 0 {
				return jsErr("unmatched )")
			}
			return nil
		case '|':
			s.out.WriteByte('|')
			s.pos++
			continue
		}
		quantifiable, err := s.term(depth)
		if err != nil {
			return err
		}
		if err := s.quantifier(quantifiable); err != nil {
			return err
		}
	}
	if depth > 0 {
		return jsErr("unterminated group")
	}
	return nil
}

// term scans one atom or assertion and reports whether a quantifier may follow.
func (s *scanner) term(depth int) (bool, error) {
	c := s.peek(0)
	switch c {
	case '^':
		s.pos++
		s.out.WriteByte('^')
		return false, nil
	case '$':
		s.pos++
		if s.target == dialectNET {
			s.out.WriteString(`\z`) // .NET's $ also matches before a final \n
		} else {
			s.out.WriteByte('$')
		}
		return false, nil
	case '.':
		s.pos++
		s.writeSet(lineTerminators, true)
		return true, nil
	case '(':
		return s.group(depth)
	case '[':
		return true, s.class()
	case '\\':
		return s.atomEscape()
	case '*', '+', '?':
		return false, jsErr("nothing to repeat")
	case '{':
		if _, _, _, ok := s.braceQuantifier(); ok {
			return false, jsErr("nothing to repeat")
		}
		if s.unicode {
			return false, jsErr("lone {")
		}
		s.pos++
		s.out.WriteString(`\{`)
		return true, nil
	case '}', ']':
		if s.unicode {
			return false, jsErr("lone %c", c)
		}
		s.pos++
		s.out.WriteString(`\` + string(c))
		return true, nil
	}
	s.pos++
	s.writeLiteral(c)
	return true, nil
}

func (s *scanner) group(depth int) (bool, error) {
	s.pos++ // (
	quantifiable := true
	if s.peek(0) == '?' {
		switch {
		case s.peek(1) == ':':
			s.pos += 2
			s.out.WriteString("(?:")
		case s.peek(1) == '=' || s.peek(1) == '!':
			if s.prefilter {
				s.pos += 2
				return !s.unicode, s.skipLookaround(depth)
			}
			if s.target == dialectRE2 {
				return false, errNotRE2
			}
			s.out.WriteString("(?" + string(s.peek(1)))
			s.pos += 2
			// Annex B: a lookahead is quantifiable in non-unicode mode.
			quantifiable = !s.unicode
		case s.peek(1) == '<' && (s.peek(2) == '=' || s.peek(2) == '!'):
			if s.prefilter {
				s.pos += 3
				return false, s.skipLookaround(depth)
			}
			if s.target == dialectRE2 {
				return false, errNotRE2
			}
			s.out.WriteString("(?<" + string(s.peek(2)))
			s.pos += 3
			quantifiable = false
		case s.peek(1) == '<':
			end := s.pos + 2
			for end < len(s.src) && s.src[end] != '>' {
				if !isIdentRune(s.src[end], end == s.pos+2) {
					return false, jsErr("invalid group name")
				}
				end++
			}
			if end >= len(s.src) || end == s.pos+2 {
				return false, jsErr("invalid group name")
			}
			name := string(s.src[s.pos+2 : end])
			switch {
			case s.prefilter && !isASCIIIdent(name):
				s.out.WriteString("(?:")
			case s.target == dialectRE2 && !isASCIIIdent(name):
				return false, errNotRE2
			default:
				s.out.WriteString("(?<" + name + ">")
			}
			s.pos = end + 1
		default:
			// (?i) mid-pattern, (?P<..>), (?>..), (?#..): not JavaScript syntax
			// in the pinned Node, so RegExp throws.
			return false, jsErr("invalid group")
		}
	} else {
		s.out.WriteByte('(')
	}
	if err := s.alternation(depth + 1); err != nil {
		return false, err
	}
	if s.peek(0) != ')' {
		return false, jsErr("unterminated group")
	}
	s.pos++
	s.out.WriteByte(')')
	return quantifiable, nil
}

func isIdentRune(r rune, first bool) bool {
	if r == '$' || r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
		return true
	}
	if !first && r >= '0' && r <= '9' {
		return true
	}
	return r > 0x7F
}

func isASCIIIdent(s string) bool {
	for i, r := range s {
		if !(r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (i > 0 && r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

// braceQuantifier parses {n}, {n,} or {n,m} at the current position without
// consuming it.
func (s *scanner) braceQuantifier() (lo, hi int, size int, ok bool) {
	if s.peek(0) != '{' {
		return 0, 0, 0, false
	}
	i := s.pos + 1
	start := i
	for i < len(s.src) && s.src[i] >= '0' && s.src[i] <= '9' {
		i++
	}
	if i == start {
		return 0, 0, 0, false
	}
	lo, _ = strconv.Atoi(string(s.src[start:i]))
	hi = lo
	if i < len(s.src) && s.src[i] == ',' {
		i++
		hs := i
		for i < len(s.src) && s.src[i] >= '0' && s.src[i] <= '9' {
			i++
		}
		if i == hs {
			hi = -1
		} else {
			hi, _ = strconv.Atoi(string(s.src[hs:i]))
		}
	}
	if i >= len(s.src) || s.src[i] != '}' {
		return 0, 0, 0, false
	}
	return lo, hi, i + 1 - s.pos, true
}

func (s *scanner) quantifier(quantifiable bool) error {
	c := s.peek(0)
	var q string
	switch c {
	case '*', '+', '?':
		q = string(c)
		s.pos++
	case '{':
		lo, hi, size, ok := s.braceQuantifier()
		if !ok {
			return nil // a literal brace; the next term writes it
		}
		if hi >= 0 && hi < lo {
			return jsErr("numbers out of order in quantifier")
		}
		q = string(s.src[s.pos : s.pos+size])
		if s.target == dialectRE2 && (lo > 1000 || hi > 1000) {
			if !s.prefilter {
				return errNotRE2
			}
			// At least min(lo, 1000) repeats, no upper bound: a superset.
			q = "{" + strconv.Itoa(min(lo, 1000)) + ",}"
		}
		s.pos += size
	default:
		return nil
	}
	if !quantifiable {
		return jsErr("nothing to repeat")
	}
	s.out.WriteString(q)
	if s.peek(0) == '?' {
		s.pos++
		s.out.WriteByte('?')
	}
	switch s.peek(0) {
	case '*', '+', '?':
		return jsErr("nothing to repeat")
	case '{':
		if _, _, _, ok := s.braceQuantifier(); ok {
			return jsErr("nothing to repeat")
		}
	}
	return nil
}

// atomEscape scans \X outside a class.
func (s *scanner) atomEscape() (bool, error) {
	s.pos++ // backslash
	if s.eof() {
		return false, jsErr(`\ at end of pattern`)
	}
	c := s.peek(0)
	s.pos++
	switch c {
	case 'b', 'B':
		s.writeWordBoundary(c == 'B')
		return false, nil
	case 'd', 'D', 'w', 'W':
		s.writeShorthand(c, false)
		return true, nil
	case 's':
		s.writeSet(jsWhitespace, false)
		return true, nil
	case 'S':
		s.writeSet(jsWhitespace, true)
		return true, nil
	case '1', '2', '3', '4', '5', '6', '7', '8', '9':
		start := s.pos - 1
		for !s.eof() && s.peek(0) >= '0' && s.peek(0) <= '9' {
			s.pos++
		}
		n, err := strconv.Atoi(string(s.src[start:s.pos]))
		if err == nil && n <= s.groups {
			if s.prefilter {
				s.out.WriteString(anyText)
				return true, nil
			}
			if s.target == dialectRE2 {
				return false, errNotRE2
			}
			s.out.WriteString(`\` + strconv.Itoa(n))
			return true, nil
		}
		if s.unicode {
			return false, jsErr("invalid escape")
		}
		// A non-Unicode escape without a corresponding capture is a legacy
		// octal escape or the identity escape for the digit 8 or 9.
		s.pos = start + 1
		s.writeLiteral(s.legacyDecimalEscape(c))
		return true, nil
	case 'k':
		if s.named || s.unicode {
			if s.target == dialectRE2 && !s.prefilter {
				return false, errNotRE2
			}
			if s.peek(0) != '<' {
				return false, jsErr("invalid named reference")
			}
			end := s.pos
			for end < len(s.src) && s.src[end] != '>' {
				end++
			}
			if end >= len(s.src) {
				return false, jsErr("invalid named reference")
			}
			if s.prefilter {
				s.out.WriteString(anyText)
			} else {
				s.out.WriteString(`\k` + string(s.src[s.pos:end+1]))
			}
			s.pos = end + 1
			return true, nil
		}
		s.writeLiteral('k')
		return true, nil
	}
	r, err := s.characterEscape(c, false)
	if err != nil {
		return false, err
	}
	if r >= 0 && !s.writeSurrogateRange(r) {
		s.writeLiteral(r)
	}
	return true, nil // r < 0: a property escape, already written
}

// A non-Unicode JavaScript pattern may express an astral code-point range
// as a fixed high surrogate followed by a class of low surrogates.
func (s *scanner) writeSurrogateRange(high rune) bool {
	const width = 15 // [\uXXXX-\uYYYY]
	if s.unicode || high < 0xd800 || high > 0xdbff || s.peek(0) != '[' ||
		s.peek(7) != '-' || s.peek(width-1) != ']' ||
		strings.ContainsRune("*+?{", s.peek(width)) {
		return false
	}
	readLow := func(at int) rune {
		if s.peek(at) != '\\' || s.peek(at+1) != 'u' {
			return 0
		}
		value, err := strconv.ParseUint(string(s.src[s.pos+at+2:s.pos+at+6]), 16, 16)
		if err != nil || value < 0xdc00 || value > 0xdfff {
			return 0
		}
		return rune(value)
	}
	first, last := readLow(1), readLow(8)
	if first == 0 || last < first {
		return false
	}
	s.pos += width
	s.out.WriteByte('[')
	writeClassRune(s.out, utf16.DecodeRune(high, first), s.target)
	s.out.WriteByte('-')
	writeClassRune(s.out, utf16.DecodeRune(high, last), s.target)
	s.out.WriteByte(']')
	return true
}

// legacyDecimalEscape implements the Annex B two- or three-digit octal
// grammar. The first digit has already been consumed.
func (s *scanner) legacyDecimalEscape(first rune) rune {
	if first > '7' {
		return first
	}
	value := first - '0'
	maxMore := 1
	if first <= '3' {
		maxMore = 2
	}
	for range maxMore {
		digit := s.peek(0)
		if digit < '0' || digit > '7' {
			break
		}
		value = value*8 + digit - '0'
		s.pos++
	}
	return value
}

// characterEscape resolves an escape that denotes one character (or, for \p in
// unicode mode, writes a property and returns -1). inClass changes \b and -.
func (s *scanner) characterEscape(c rune, inClass bool) (rune, error) {
	switch c {
	case 'f':
		return '\f', nil
	case 'n':
		return '\n', nil
	case 'r':
		return '\r', nil
	case 't':
		return '\t', nil
	case 'v':
		return '\v', nil
	case '0':
		if d := s.peek(0); d >= '0' && d <= '9' {
			if s.unicode {
				return 0, jsErr("invalid decimal escape")
			}
			return s.legacyDecimalEscape('0'), nil
		}
		return 0, nil
	case 'c':
		if l := s.peek(0); (l >= 'a' && l <= 'z') || (l >= 'A' && l <= 'Z') {
			s.pos++
			return l % 32, nil
		}
		if s.unicode {
			return 0, jsErr("invalid control escape")
		}
		return 0, errNotRE2 // \c then a non-letter: a literal backslash in Annex B
	case 'x':
		if isHex(s.peek(0)) && isHex(s.peek(1)) {
			v, _ := strconv.ParseUint(string(s.src[s.pos:s.pos+2]), 16, 32)
			s.pos += 2
			return rune(v), nil
		}
		if s.unicode {
			return 0, jsErr("invalid \\x escape")
		}
		return 'x', nil
	case 'u':
		if r, ok := s.unicodeEscape(); ok {
			return r, nil
		}
		if s.unicode {
			return 0, jsErr("invalid \\u escape")
		}
		return 'u', nil
	case 'p', 'P':
		if !s.unicode {
			return c, nil
		}
		p, err := s.property(c == 'P')
		if err != nil {
			return 0, err
		}
		if inClass {
			s.classProp = p
		} else {
			s.out.WriteString(p)
		}
		return -1, nil
	case '-':
		if s.unicode && !inClass {
			return 0, jsErr("invalid escape \\-")
		}
		return '-', nil
	}
	if s.unicode {
		// IdentityEscape[U]: SyntaxCharacter or /.
		if strings.ContainsRune(`^$\.*+?()[]{}|/`, c) {
			return c, nil
		}
		return 0, jsErr("invalid escape \\%c", c)
	}
	return c, nil // Annex B identity escape: the character itself
}

func isHex(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
}

// unicodeEscape reads the hex after \u: four digits (a surrogate pair written
// as two escapes is one code point in unicode mode, and is folded to one here
// too, since the port scans code points), or {hex} in unicode mode.
func (s *scanner) unicodeEscape() (rune, bool) {
	if s.unicode && s.peek(0) == '{' {
		end := s.pos + 1
		for end < len(s.src) && isHex(s.src[end]) {
			end++
		}
		if end == s.pos+1 || end >= len(s.src) || s.src[end] != '}' {
			return 0, false
		}
		v, err := strconv.ParseUint(string(s.src[s.pos+1:end]), 16, 32)
		if err != nil || v > 0x10FFFF {
			return 0, false
		}
		s.pos = end + 1
		return rune(v), true
	}
	for i := 0; i < 4; i++ {
		if !isHex(s.peek(i)) {
			return 0, false
		}
	}
	v, _ := strconv.ParseUint(string(s.src[s.pos:s.pos+4]), 16, 32)
	s.pos += 4
	r := rune(v)
	if r >= 0xD800 && r <= 0xDBFF && s.peek(0) == '\\' && s.peek(1) == 'u' {
		lo := 0
		ok := true
		for i := 2; i < 6; i++ {
			if !isHex(s.peek(i)) {
				ok = false
				break
			}
		}
		if ok {
			v2, _ := strconv.ParseUint(string(s.src[s.pos+2:s.pos+6]), 16, 32)
			lo = int(v2)
			if lo >= 0xDC00 && lo <= 0xDFFF {
				s.pos += 6
				return 0x10000 + (r-0xD800)<<10 + rune(lo-0xDC00), true
			}
		}
	}
	return r, true
}

// property reads \p{..} / \P{..} in unicode mode and returns its RE2 form.
func (s *scanner) property(negated bool) (string, error) {
	if s.peek(0) != '{' {
		return "", jsErr("invalid property name")
	}
	end := s.pos + 1
	for end < len(s.src) && s.src[end] != '}' {
		end++
	}
	if end >= len(s.src) {
		return "", jsErr("invalid property name")
	}
	body := string(s.src[s.pos+1 : end])
	s.pos = end + 1
	name := body
	if k, v, ok := strings.Cut(body, "="); ok {
		switch k {
		case "Script", "sc", "Script_Extensions", "scx", "General_Category", "gc":
			name = v
		default:
			return "", jsErr("invalid property name")
		}
	}
	if s.target == dialectNET || !goKnowsProperty(name) {
		// .NET names Unicode categories differently; leave such a pattern to a
		// gap rather than guess.
		return "", errNotRE2
	}
	p := `\p{`
	if negated {
		p = `\P{`
	}
	return p + name + "}", nil
}

func goKnowsProperty(name string) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	_, err := regexp.Compile(`\p{` + name + `}`)
	return err == nil
}

// class scans [...] and writes it in the target dialect.
func (s *scanner) class() error {
	s.pos++ // [
	negated := false
	if s.peek(0) == '^' {
		negated = true
		s.pos++
	}
	if s.peek(0) == ']' {
		s.pos++
		// [] matches nothing and [^] matches any character in JavaScript;
		// Go would read ] as the first member.
		if negated {
			s.writeAny()
		} else {
			s.writeNothing()
		}
		return nil
	}
	var members strings.Builder
	hasNotSpace := false
	hasSpace := false
	// items record what the class holds, to compute a negated class with \S.
	var items []classItem
	for {
		if s.eof() {
			return jsErr("unterminated character class")
		}
		if s.peek(0) == ']' {
			s.pos++
			break
		}
		lo, loClass, err := s.classAtom(&members, &hasSpace, &hasNotSpace)
		if err != nil {
			return err
		}
		if loClass {
			items = append(items, classItem{short: s.lastShort})
		}
		if s.peek(0) == '-' && s.peek(1) != ']' && s.peek(1) != -1 {
			s.pos++ // -
			hi, hiClass, err := s.classAtom(&members, &hasSpace, &hasNotSpace)
			if err != nil {
				return err
			}
			if hiClass {
				items = append(items, classItem{short: s.lastShort})
			}
			if loClass || hiClass {
				if s.unicode {
					return jsErr("invalid character class range")
				}
				// Annex B: a class escape in a range is a union with '-'.
				if !loClass {
					writeClassRune(&members, lo, s.target)
					items = append(items, classItem{lo: lo, hi: lo})
				}
				members.WriteString(`\-`)
				items = append(items, classItem{lo: '-', hi: '-'})
				if !hiClass {
					writeClassRune(&members, hi, s.target)
					items = append(items, classItem{lo: hi, hi: hi})
				}
				continue
			}
			if hi < lo {
				return jsErr("range out of order in character class")
			}
			writeClassRune(&members, lo, s.target)
			members.WriteByte('-')
			writeClassRune(&members, hi, s.target)
			items = append(items, classItem{lo: lo, hi: hi})
			continue
		}
		if !loClass {
			writeClassRune(&members, lo, s.target)
			items = append(items, classItem{lo: lo, hi: lo})
		}
	}
	body := members.String()
	if hasNotSpace && hasSpace && s.target == dialectRE2 {
		// [\s\S] and its kin: every character (negated: none).
		if negated {
			s.writeNothing()
		} else {
			s.writeAny()
		}
		return nil
	}
	if hasNotSpace && s.target == dialectRE2 {
		// \S inside a class: RE2's \S is ASCII-only, so a positive class becomes
		// an alternation with JavaScript's non-whitespace set, and a negated one
		// ([^\S\n] and the like) is the whitespace the other items leave out.
		if negated {
			var keep []rune
			for _, w := range jsWhitespace {
				in := false
				for _, it := range items {
					m, ok := it.contains(w)
					if !ok {
						return errNotRE2
					}
					if m {
						in = true
						break
					}
				}
				if !in {
					keep = append(keep, w)
				}
			}
			if len(keep) == 0 {
				s.writeNothing()
			} else {
				s.writeSet(keep, false)
			}
			return nil
		}
		s.out.WriteString("(?:")
		if body != "" {
			s.out.WriteString("[" + body + "]|")
		}
		s.writeSet(jsWhitespace, true)
		s.out.WriteString(")")
		return nil
	}
	if body == "" {
		if negated {
			s.writeAny()
		} else {
			s.writeNothing()
		}
		return nil
	}
	if negated {
		s.out.WriteString("[^" + body + "]")
	} else {
		s.out.WriteString("[" + body + "]")
	}
	return nil
}

// classItem is one member of a class: a range (a single rune has lo == hi) or
// a shorthand (\d, \w, \s, ...; 'p' for a property).
type classItem struct {
	lo, hi rune
	short  rune
}

// contains reports whether the item matches w, for whitespace runes only;
// ok is false when that cannot be decided here (a property).
func (it classItem) contains(w rune) (match, ok bool) {
	switch it.short {
	case 0:
		return w >= it.lo && w <= it.hi, true
	case 'd', 'w':
		return false, true
	case 'D', 'W':
		return true, true
	case 's':
		return true, true
	case 'S':
		return false, true
	}
	return false, false
}

// classAtom scans one class member. A shorthand (\d, \w, \s, ...) is written
// to members directly and reported as isClass.
func (s *scanner) classAtom(members *strings.Builder, hasSpace, hasNotSpace *bool) (r rune, isClass bool, err error) {
	c := s.peek(0)
	if c != '\\' {
		s.pos++
		return c, false, nil
	}
	s.pos++
	if s.eof() {
		return 0, false, jsErr(`\ at end of pattern`)
	}
	c = s.peek(0)
	s.pos++
	s.lastShort = c
	switch c {
	case 'd', 'D', 'w', 'W':
		if s.target == dialectNET {
			switch c {
			case 'd':
				members.WriteString("0-9")
			case 'w':
				members.WriteString("a-zA-Z0-9_")
			default:
				members.WriteString(`\` + string(c))
			}
		} else {
			members.WriteString(`\` + string(c))
		}
		return 0, true, nil
	case 's':
		*hasSpace = true
		for _, w := range jsWhitespace {
			writeClassRune(members, w, s.target)
		}
		return 0, true, nil
	case 'S':
		*hasNotSpace = true
		if s.target == dialectNET {
			members.WriteString(`\S`)
		}
		return 0, true, nil
	case 'b':
		return '\b', false, nil
	case 'B':
		if s.unicode {
			return 0, false, jsErr("invalid class escape")
		}
		return 'B', false, nil
	case '-':
		return '-', false, nil
	case '1', '2', '3', '4', '5', '6', '7', '8', '9':
		if s.unicode {
			return 0, false, jsErr("invalid class escape")
		}
		return s.legacyDecimalEscape(c), false, nil
	case 'k':
		if s.unicode {
			return 0, false, jsErr("invalid class escape")
		}
		return 'k', false, nil
	}
	r, err = s.characterEscape(c, true)
	if err != nil {
		return 0, false, err
	}
	if r < 0 {
		// A property escape: Go accepts \p{..} inside a class.
		s.lastShort = 'p'
		members.WriteString(s.classProp)
		s.classProp = ""
		return 0, true, nil
	}
	return r, false, nil
}

// writeClassRune writes one rune as a class member, escaped for the target.
func writeClassRune(b *strings.Builder, r rune, target dialect) {
	if r < 0x20 || r == 0x7F || r > 0x7E {
		writeHexRune(b, r, target)
		return
	}
	if strings.ContainsRune(`\]^-[`, r) {
		b.WriteByte('\\')
	}
	b.WriteRune(r)
}

func writeHexRune(b *strings.Builder, r rune, target dialect) {
	if target == dialectNET {
		if r <= 0xFFFF {
			fmt.Fprintf(b, `\u%04X`, r)
			return
		}
		// regexp2 matches runes, so an astral character is one literal.
		b.WriteRune(r)
		return
	}
	fmt.Fprintf(b, `\x{%X}`, r)
}

// writeLiteral writes one rune outside a class.
func (s *scanner) writeLiteral(r rune) {
	switch {
	case r < 0x20 || r >= 0x7F:
		writeHexRune(s.out, r, s.target)
	case strings.ContainsRune(`\.+*?()|[]{}^$`, r):
		s.out.WriteByte('\\')
		s.out.WriteRune(r)
	case (r == ' ' || r == '#') && s.target == dialectNET:
		// Escaped, so the .NET output does not depend on IgnorePatternWhitespace.
		s.out.WriteByte('\\')
		s.out.WriteRune(r)
	default:
		s.out.WriteRune(r)
	}
}

// writeSet writes a class of the given runes (negated or not).
func (s *scanner) writeSet(set []rune, negated bool) {
	s.out.WriteByte('[')
	if negated {
		s.out.WriteByte('^')
	}
	for _, r := range set {
		writeClassRune(s.out, r, s.target)
	}
	s.out.WriteByte(']')
}

func (s *scanner) writeAny() {
	if s.target == dialectNET {
		s.out.WriteString(`[\s\S]`)
		return
	}
	s.out.WriteString(`[\x{0}-\x{10FFFF}]`)
}

func (s *scanner) writeNothing() {
	if s.target == dialectNET {
		s.out.WriteString(`[^\s\S]`)
		return
	}
	s.out.WriteString(`[^\x{0}-\x{10FFFF}]`)
}

// asciiWord is JavaScript's \w (non-unicode mode).
const asciiWord = "a-zA-Z0-9_"

func (s *scanner) writeShorthand(c rune, _ bool) {
	if s.target == dialectRE2 {
		// RE2's \d \w \D \W are ASCII, as JavaScript's are.
		s.out.WriteString(`\` + string(c))
		return
	}
	switch c {
	case 'd':
		s.out.WriteString("[0-9]")
	case 'D':
		s.out.WriteString("[^0-9]")
	case 'w':
		s.out.WriteString("[" + asciiWord + "]")
	case 'W':
		s.out.WriteString("[^" + asciiWord + "]")
	}
}

// writeWordBoundary writes JavaScript's ASCII \b or \B.
func (s *scanner) writeWordBoundary(negated bool) {
	if s.target == dialectRE2 {
		if negated {
			s.out.WriteString(`\B`)
		} else {
			s.out.WriteString(`\b`)
		}
		return
	}
	w := "[" + asciiWord + "]"
	if negated {
		s.out.WriteString("(?:(?<=" + w + ")(?=" + w + ")|(?<!" + w + ")(?!" + w + "))")
		return
	}
	s.out.WriteString("(?:(?<=" + w + ")(?!" + w + ")|(?<!" + w + ")(?=" + w + "))")
}

// countCaptureGroups counts the capture groups JavaScript numbers: ( not
// followed by ?, plus (?<name>, outside classes and escapes.
func countCaptureGroups(src []rune) int {
	n := 0
	inClass := false
	for i := 0; i < len(src); i++ {
		switch c := src[i]; {
		case c == '\\':
			i++
		case inClass:
			if c == ']' {
				inClass = false
			}
		case c == '[':
			inClass = true
		case c == '(':
			if i+1 < len(src) && src[i+1] == '?' {
				if i+2 < len(src) && src[i+2] == '<' && i+3 < len(src) && src[i+3] != '=' && src[i+3] != '!' {
					n++
				}
				continue
			}
			n++
		}
	}
	return n
}

func hasNamedGroup(src []rune) bool {
	inClass := false
	for i := 0; i < len(src); i++ {
		switch c := src[i]; {
		case c == '\\':
			i++
		case inClass:
			if c == ']' {
				inClass = false
			}
		case c == '[':
			inClass = true
		case c == '(':
			if i+3 < len(src) && src[i+1] == '?' && src[i+2] == '<' && src[i+3] != '=' && src[i+3] != '!' {
				return true
			}
		}
	}
	return false
}

// utf16Len is the length JavaScript reports for s (UTF-16 code units).
func utf16Len(s string) int {
	n := 0
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}
