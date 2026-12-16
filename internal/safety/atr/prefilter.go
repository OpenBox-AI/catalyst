package atr

import (
	"regexp/syntax"
	"strings"
	"unicode"
	"unicode/utf8"
)

// minLiteral is the shortest single literal (in bytes) a prefilter keeps. A
// set of alternatives (one literal per branch of an alternation, or the runes
// of a small class) is kept whatever its members' lengths: it is still a
// necessary condition, only a less selective one.
const minLiteral = 3

// maxClassRunes is the largest character class expanded into literals.
const maxClassRunes = 32

// requiredLiterals extracts, conservatively, a set of case-folded literals one
// of which every match of the RE2 pattern must contain, matched with (?i) or
// not. It parses the pattern case-sensitively (cheaper) and folds every
// literal and the text, which is a necessary condition either way: a concatenation yields
// its longest literal (a lone literal must be at least three bytes), an
// alternation one literal per branch or none, a class of at most 32 runes one
// literal per rune, a larger class or an optional part none. An empty result means the
// pattern always runs. One implementation serves the synchronous engine and
// the scanner; regexp2 patterns get theirs from regexp2Literals.
func requiredLiterals(pattern string) []string {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil
	}
	set := literalSet(re)
	if len(set) == 0 || (len(set) == 1 && len(set[0]) < minLiteral) || minLen(set) == 0 {
		return nil
	}
	return set
}

// literalSet returns a necessary condition for re as an OR of literals, or nil
// when it can state none.
func literalSet(re *syntax.Regexp) []string {
	switch re.Op {
	case syntax.OpLiteral:
		return []string{foldString(string(re.Rune))}
	case syntax.OpCharClass:
		// A small class is one of its runes: each becomes a one-rune literal.
		n := 0
		for i := 0; i+1 < len(re.Rune); i += 2 {
			n += int(re.Rune[i+1]-re.Rune[i]) + 1
			if n > maxClassRunes {
				return nil
			}
		}
		var out []string
		for i := 0; i+1 < len(re.Rune); i += 2 {
			for r := re.Rune[i]; r <= re.Rune[i+1]; r++ {
				out = append(out, string(foldRune(r)))
			}
		}
		return dedupe(out)
	case syntax.OpCapture:
		return literalSet(re.Sub[0])
	case syntax.OpPlus:
		return literalSet(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min >= 1 {
			return literalSet(re.Sub[0])
		}
		return nil
	case syntax.OpAlternate:
		var out []string
		for _, sub := range re.Sub {
			s := literalSet(sub)
			if len(s) == 0 {
				return nil
			}
			out = append(out, s...)
		}
		return dedupe(out)
	case syntax.OpConcat:
		var best []string
		var run strings.Builder
		consider := func(s []string) {
			if len(s) > 0 && minLen(s) > minLen(best) {
				best = s
			}
		}
		flush := func() {
			if run.Len() > 0 {
				consider([]string{run.String()})
				run.Reset()
			}
		}
		for _, sub := range re.Sub {
			if sub.Op == syntax.OpLiteral {
				run.WriteString(foldString(string(sub.Rune)))
				continue
			}
			flush()
			consider(literalSet(sub))
		}
		flush()
		return best
	}
	return nil
}

func minLen(set []string) int {
	if len(set) == 0 {
		return 0
	}
	m := len(set[0])
	for _, s := range set[1:] {
		if len(s) < m {
			m = len(s)
		}
	}
	return m
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// foldRune maps r to one representative of its simple case-folding orbit (the
// orbit's smallest member, lower-cased when that is an ASCII capital), so that
// two runes Go's (?i) treats as equal fold to the same rune: K, k and the
// Kelvin sign all become k; S, s and long s become s.
func foldRune(r rune) rune {
	if r < utf8.RuneSelf {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}
	m := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < m {
			m = f
		}
	}
	if 'A' <= m && m <= 'Z' {
		return m + 'a' - 'A'
	}
	return m
}

// foldString folds every rune of s.
func foldString(s string) string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if ascii {
		return strings.ToLower(s)
	}
	return strings.Map(foldRune, s)
}

// passes reports whether a pattern with these literals can match folded text.
func passes(literals []string, folded string) bool {
	if len(literals) == 0 {
		return true
	}
	for _, l := range literals {
		if strings.Contains(folded, l) {
			return true
		}
	}
	return false
}

// regexp2Literals is the prefilter of a pattern in the regexp2 lane: the
// required literals of its RE2 superset (rewriteForPrefilter) and the further
// sets extraLiteralSets finds there, kept only when every literal is ASCII.
// regexp2 compares case-insensitively by unicode.ToLower, which for ASCII
// agrees with foldRune except on the runes in toLowerASCII; prefilterPasses
// runs the pattern whenever the text holds one of those.
func regexp2Literals(source string, unicode bool) ([]string, [][]string) {
	out, err := rewriteForPrefilter(source, unicode)
	if err != nil {
		return nil, nil
	}
	lits := requiredLiterals(out)
	if !allASCII(lits) {
		return nil, nil
	}
	return lits, extraLiteralSets(out, lits, true)
}

// toLowerASCII holds, as foldRune leaves them, the non-ASCII runes that
// unicode.ToLower maps to an ASCII rune foldRune does not map them to (the
// capital I with dot above lowers to i). Such a rune in a text can match an
// ASCII literal in regexp2 while its folded form does not contain it.
// TestToLowerASCIIIsEveryRune derives it from the Unicode tables.
const toLowerASCII = "İ"

// foldedText is a text as the prefilter reads it: case-folded (foldString),
// and whether it holds a rune of toLowerASCII, worked out once per text
// rather than once per pattern.
type foldedText struct {
	s             string
	lowersToASCII bool
}

// foldForPrefilter folds s for the prefilter.
func foldForPrefilter(s string) foldedText {
	f := foldString(s)
	return foldedText{s: f, lowersToASCII: strings.ContainsAny(f, toLowerASCII)}
}

// prefilterPasses applies p's prefilter to folded text: its literals, then
// each further set. A regexp2 pattern always runs on a text holding a rune
// of toLowerASCII.
func prefilterPasses(p *Compiled, folded foldedText) bool {
	switch p.Lane {
	case LaneRE2:
	case LaneRegexp2:
		if folded.lowersToASCII {
			return true
		}
	default:
		return true
	}
	if !passes(p.literals, folded.s) {
		return false
	}
	for _, set := range p.alsoNeeds {
		if !passes(set, folded.s) {
			return false
		}
	}
	return true
}

// literalCNF returns necessary conditions for re as an AND of OR-sets of
// literals: every match contains, for each set, at least one of its members.
// A concatenation needs what each part needs (a run of literal parts is one
// literal); an alternation falls back to literalSet's one set; a part that
// can be absent needs nothing.
func literalCNF(re *syntax.Regexp) [][]string {
	switch re.Op {
	case syntax.OpLiteral, syntax.OpCharClass, syntax.OpAlternate:
		if s := literalSet(re); len(s) > 0 {
			return [][]string{s}
		}
		return nil
	case syntax.OpCapture, syntax.OpPlus:
		return literalCNF(re.Sub[0])
	case syntax.OpRepeat:
		if re.Min >= 1 {
			return literalCNF(re.Sub[0])
		}
		return nil
	case syntax.OpConcat:
		var out [][]string
		var run strings.Builder
		flush := func() {
			if run.Len() > 0 {
				out = append(out, []string{run.String()})
				run.Reset()
			}
		}
		for _, sub := range re.Sub {
			if sub.Op == syntax.OpLiteral {
				run.WriteString(foldString(string(sub.Rune)))
				continue
			}
			flush()
			out = append(out, literalCNF(sub)...)
		}
		flush()
		return out
	}
	return nil
}

// extraLiteralSets is the rest of a pattern's necessary conditions beyond
// primary (its requiredLiterals): the selective sets of literalCNF, each a
// set whose members are all at least minLiteral bytes, other than primary.
func extraLiteralSets(pattern string, primary []string, asciiOnly bool) [][]string {
	if len(primary) == 0 {
		return nil
	}
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil
	}
	key := strings.Join(primary, "\x00")
	seen := map[string]bool{key: true}
	var out [][]string
	for _, set := range literalCNF(re) {
		if minLen(set) < minLiteral {
			continue
		}
		if asciiOnly && !allASCII(set) {
			continue
		}
		k := strings.Join(set, "\x00")
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, set)
	}
	return out
}

func allASCII(set []string) bool {
	for _, l := range set {
		for i := 0; i < len(l); i++ {
			if l[i] >= utf8.RuneSelf {
				return false
			}
		}
	}
	return true
}
