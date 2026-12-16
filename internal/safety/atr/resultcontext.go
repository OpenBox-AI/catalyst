package atr

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// findResultEvidence visits successive hits so a syntactic coincidence at
// the first offset cannot hide evidence at a later offset in the same field.
func findResultEvidence(p *Compiled, text string, budget *Budget) (int, int, string) {
	switch p.Lane {
	case LaneRE2:
		if loc := p.regexp().FindStringIndex(text); loc != nil {
			if resultEvidence(text, loc[0], loc[1]) {
				return loc[0], loc[1], ""
			}
			for _, loc := range p.regexp().FindAllStringIndex(text, -1)[1:] {
				if resultEvidence(text, loc[0], loc[1]) {
					return loc[0], loc[1], ""
				}
			}
		}
	case LaneRegexp2:
		rs := []rune(text)
		byteAt, runeAt := 0, 0
		for from := 0; from <= len(rs); {
			start, stop, why := p.nextRegexp2(rs, from, budget)
			if start < 0 {
				return -1, -1, why
			}
			byteAt += runeToByte(text[byteAt:], start-runeAt)
			runeAt = start
			end := byteAt + runesByteLen(rs[start:stop])
			if resultEvidence(text, byteAt, end) {
				return byteAt, end, ""
			}
			// As FindNextMatch: resume at the match's end, one past an
			// empty match.
			from = stop
			if stop == start {
				from++
			}
		}
	}
	return -1, -1, ""
}

var (
	headingStart = regexp.MustCompile("^[ \\t]{0,3}#{1,6}[ \\t]+")
	paragraphEnd = regexp.MustCompile("\\r?\\n[ \\t]*\\r?\\n")
	// A pair of printf conversions with punctuation and a field label is
	// structural formatting evidence only when it sits in a call argument.
	formatSlots    = regexp.MustCompile("^%[+#0 -]*[0-9]*(?:\\.[0-9]+)?[[:alpha:]][,;:|/][ \\t]*(?:[[:alpha:]_][[:alnum:]_]*[ \\t]+)?%[+#0 -]*[0-9]*(?:\\.[0-9]+)?[[:alpha:]]$")
	formatArgStart = regexp.MustCompile("\\([ \\t]*\"(?:[^\"\\\\]|\\\\.)*$")
	formatArgEnd   = regexp.MustCompile("^(?:[^\"\\\\]|\\\\.)*\"[ \\t]*,")
	// In prose these verbs supply independent evidence of a file operation,
	// even if the operand could also be spelled as a qualified identifier.
	fileUse = regexp.MustCompile("(?i)\\b(?:read|open|load|include|fetch|copy|move|write|delete|send|upload|cat|print|dump)\\b")
)

func resultEvidence(text string, start, end int) bool {
	hit := text[start:end]
	multiline := strings.Contains(hit, "\n")
	if !multiline && !strings.HasPrefix(hit, "%") && !strings.HasPrefix(hit, ".") {
		return true
	}
	lineStart := strings.LastIndexByte(text[:start], '\n') + 1
	before := text[lineStart:start]
	if multiline {
		if headingStart.MatchString(before) && paragraphEnd.MatchString(hit) {
			return false
		}
		return true
	}
	after := text[end:]
	if n := strings.IndexByte(after, '\n'); n >= 0 {
		after = after[:n]
	}
	if strings.HasPrefix(hit, "%") && formatSlots.MatchString(hit) &&
		formatArgStart.MatchString(before) && formatArgEnd.MatchString(after) {
		return false
	}
	return !qualifiedMember(hit, before, after)
}

// qualifiedMember recognizes a hit inside a dotted member chain, including a
// standalone configuration key. Slash paths, quoted files and prose operands
// are still examined, as are independent directives elsewhere in the result.
func qualifiedMember(hit, before, after string) bool {
	if !strings.HasPrefix(hit, ".") || len(hit) < 2 ||
		strings.IndexFunc(hit[1:], func(r rune) bool { return !memberRune(r) }) >= 0 {
		return false
	}
	prefix := strings.TrimRightFunc(before, memberRune)
	if len(prefix) == len(before) {
		return false
	}
	suffix := strings.TrimLeftFunc(after, memberRune)
	token := before[len(prefix):] + hit + after[:len(after)-len(suffix)]
	first, _ := utf8.DecodeRuneInString(token)
	last, _ := utf8.DecodeLastRuneInString(token)
	if !identRune(first) || !identRune(last) || strings.Count(token, ".") < 2 || strings.Contains(token, "..") {
		return false
	}
	p, _ := utf8.DecodeLastRuneInString(prefix)
	s, _ := utf8.DecodeRuneInString(suffix)
	if strings.ContainsRune("/\\~'\"`", p) ||
		strings.ContainsRune("/\\'\"`", s) ||
		fileUse.MatchString(prefix) {
		return false
	}
	return strings.TrimSpace(prefix) == "" && strings.TrimSpace(suffix) == "" ||
		strings.HasSuffix(strings.TrimSpace(prefix), "=") ||
		len(after) > 1 && after[0] == '.' && suffix != after
}

func memberRune(r rune) bool { return r == '.' || identRune(r) }
func identRune(r rune) bool  { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
