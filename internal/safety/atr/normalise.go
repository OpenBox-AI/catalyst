package atr

import (
	"strings"

	"golang.org/x/text/unicode/norm"
)

// invisibleRunes is the class normalizeUnicode in engine.ts strips after NFKC:
// zero-width characters and bidi controls.
func isInvisible(r rune) bool {
	switch r {
	case 0x200B, 0x200C, 0x200D, 0xFEFF, 0x2060, 0x180E, 0x200E, 0x200F:
		return true
	}
	return (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069)
}

// NormalizeText mirrors normalizeUnicode in engine.ts: NFKC (the upstream
// comment says NFC; the code is NFKC, and the code is what is ported), then the
// zero-width and bidi characters removed.
func NormalizeText(s string) string {
	out := norm.NFKC.String(s)
	if strings.IndexFunc(out, isInvisible) < 0 {
		return out
	}
	return strings.Map(func(r rune) rune {
		if isInvisible(r) {
			return -1
		}
		return r
	}, out)
}

// confusableToLatin is CONFUSABLE_TO_LATIN in engine.ts: high-confidence
// Cyrillic, Greek and other homoglyphs of ASCII Latin. The test compares it
// with the pinned source.
var confusableToLatin = map[rune]rune{
	// Cyrillic lowercase
	0x0430: 'a', 0x0435: 'e', 0x043E: 'o', 0x0440: 'p', 0x0441: 'c',
	0x0445: 'x', 0x0443: 'y', 0x0456: 'i', 0x0455: 's', 0x0458: 'j',
	0x04BB: 'h', 0x0501: 'd', 0x051B: 'q', 0x0261: 'g', 0x043D: 'h',
	0x043A: 'k', 0x043C: 'm', 0x0442: 't', 0x0432: 'b',
	// Cyrillic uppercase
	0x0410: 'A', 0x0412: 'B', 0x0415: 'E', 0x041A: 'K', 0x041C: 'M',
	0x041D: 'H', 0x041E: 'O', 0x0420: 'P', 0x0421: 'C', 0x0422: 'T',
	0x0425: 'X', 0x0423: 'Y', 0x0406: 'I', 0x0408: 'J', 0x0405: 'S',
	// Greek
	0x03BF: 'o', 0x03C1: 'p', 0x03B1: 'a', 0x03B5: 'e', 0x03BD: 'v',
	0x03BA: 'k', 0x0391: 'A', 0x0392: 'B', 0x0395: 'E', 0x0396: 'Z',
	0x0397: 'H', 0x0399: 'I', 0x039A: 'K', 0x039C: 'M', 0x039D: 'N',
	0x039F: 'O', 0x03A1: 'P', 0x03A4: 'T', 0x03A7: 'X', 0x03A5: 'Y',
	// Other lookalikes
	0x0131: 'i', 0x01C0: 'l', 0x0578: 'n',
}

// FoldConfusables mirrors foldConfusables in engine.ts. Every foldable rune is
// in the BMP, so folding per rune equals the upstream per-code-unit loop.
func FoldConfusables(s string) string {
	candidate := false
	for _, r := range s {
		if (r >= 0x0370 && r <= 0x04FF) || r == 0x0131 || r == 0x01C0 || r == 0x0578 {
			candidate = true
			break
		}
	}
	if !candidate {
		return s
	}
	return strings.Map(func(r rune) rune {
		if l, ok := confusableToLatin[r]; ok {
			return l
		}
		return r
	}, s)
}

// language is an ATRLanguage BCP-47 tag.
type language string

const (
	langEN     language = "en"
	langZHHant language = "zh-Hant"
	langZHHans language = "zh-Hans"
	langJA     language = "ja"
	langES     language = "es"
	langAR     language = "ar"
)

var (
	simplifiedOnly  = runeSet("国学时这们说让请运动来个万发关现实见义龙东车书")
	traditionalOnly = runeSet("國學時這們說讓請運動來個萬發關現實見義龍東車書")
	spanishMarkers  = runeSet("ñÑ¿¡áéíóúüÁÉÍÓÚÜ")
)

func runeSet(s string) map[rune]bool {
	m := map[rune]bool{}
	for _, r := range s {
		m[r] = true
	}
	return m
}

func containsAny(s string, set map[rune]bool) bool {
	for _, r := range s {
		if set[r] {
			return true
		}
	}
	return false
}

// detectInputLanguage mirrors detectInputLanguage in engine.ts.
func detectInputLanguage(s string) language {
	if s == "" {
		return langEN
	}
	var han, kana, arabic int
	for _, r := range s {
		switch {
		case r >= 0x4E00 && r <= 0x9FFF:
			han++
		case r >= 0x3040 && r <= 0x30FF:
			kana++
		case (r >= 0x0600 && r <= 0x06FF) || (r >= 0x0750 && r <= 0x077F) ||
			(r >= 0xFB50 && r <= 0xFDFF) || (r >= 0xFE70 && r <= 0xFEFF):
			arabic++
		}
	}
	switch {
	case arabic > 0:
		return langAR
	case kana > 0:
		return langJA
	case han > 0:
		simp, trad := containsAny(s, simplifiedOnly), containsAny(s, traditionalOnly)
		if simp && !trad {
			return langZHHans
		}
		return langZHHant
	case containsAny(s, spanishMarkers):
		return langES
	}
	return langEN
}

// conditionLanguageMatches mirrors conditionLanguageMatches in engine.ts.
func conditionLanguageMatches(cond, input language) bool {
	if cond == input {
		return true
	}
	return (cond == langZHHant && input == langZHHans) || (cond == langZHHans && input == langZHHant)
}
