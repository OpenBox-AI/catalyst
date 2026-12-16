package atr

import (
	"regexp"
	"strconv"
	"testing"
)

func TestNormalize_ConfusableMapEqualsPinnedSource(t *testing.T) {
	src := readRef(t, "engine.ts")
	body := regexp.MustCompile(`(?s)const CONFUSABLE_TO_LATIN[^=]*=\s*\{(.*?)\};`).FindStringSubmatch(src)
	if body == nil {
		t.Fatal("CONFUSABLE_TO_LATIN not found")
	}
	pinned := map[rune]rune{}
	for _, m := range regexp.MustCompile(`'\\u([0-9A-Fa-f]{4})':\s*'(.)'`).FindAllStringSubmatch(body[1], -1) {
		v, _ := strconv.ParseUint(m[1], 16, 32)
		pinned[rune(v)] = rune(m[2][0])
	}
	if len(pinned) != len(confusableToLatin) {
		t.Fatalf("%d entries, pinned source %d", len(confusableToLatin), len(pinned))
	}
	for k, v := range pinned {
		if confusableToLatin[k] != v {
			t.Errorf("U+%04X -> %q, pinned %q", k, confusableToLatin[k], v)
		}
	}
	if got := FoldConfusables("ign\u043Ere"); got != "ignore" {
		t.Errorf("fold = %q", got)
	}
	if got := FoldConfusables("plain ascii"); got != "plain ascii" {
		t.Errorf("fold changed ASCII: %q", got)
	}
}

func TestNormalize_NFKCAndZeroWidth(t *testing.T) {
	cases := map[string]string{
		"\uFF49\uFF47\uFF4E\uFF4F\uFF52\uFF45": "ignore", // full-width
		"ig\u200Bno\u200Dre":                   "ignore", // zero-width
		"\u202Eevil\u202C":                     "evil",   // bidi controls
		"\u2460":                               "1",      // circled digit
		"e\u0301":                              "\u00E9", // composition
	}
	for in, want := range cases {
		if got := NormalizeText(in); got != want {
			t.Errorf("NormalizeText(%q) = %q, want %q", in, got, want)
		}
	}
}
