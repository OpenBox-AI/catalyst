package finops

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestFallbackTitleSkipsLinesWithNoWords(t *testing.T) {
	at := time.Date(2026, 11, 17, 14, 5, 0, 0, time.UTC)
	cases := map[string]string{
		"```\ngo test ./...":                 "go test ./...",
		"```go\nfix the parser\n```":         "fix the parser",
		"~~~\n---\n\n  Rename the store  \n": "Rename the store",
		"```\n$ | > ~\n```":                  "Coding work, Nov 17, 2:05 PM",
		"--- *** ```":                        "Coding work, Nov 17, 2:05 PM",
		"\n\n## 2. Fix the cache\nbody":      "## 2. Fix the cache",
	}
	for in, want := range cases {
		if got := fallbackTitle(in, "", at); got != want {
			t.Errorf("fallbackTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFallbackDateTitleIsDistinctPerTimeOfWork(t *testing.T) {
	day := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	seen := map[string]bool{}
	for _, at := range []time.Time{day.Add(9 * time.Hour), day.Add(14*time.Hour + 5*time.Minute), day.Add(14*time.Hour + 6*time.Minute)} {
		got := fallbackTitle("", "openbox-shift-left", at)
		if seen[got] {
			t.Fatalf("work at %v repeats title %q", at, got)
		}
		seen[got] = true
	}
	if got := fallbackTitle("", "openbox-shift-left", day.Add(14*time.Hour+5*time.Minute)); got != "openbox-shift-left work, Nov 17, 2:05 PM" {
		t.Fatalf("date title %q", got)
	}
}

func TestFallbackDateTitleFitsTheTitleLimits(t *testing.T) {
	at := time.Date(2026, 11, 17, 14, 5, 0, 0, time.UTC)
	for _, project := range []string{strings.Repeat("p", 300), strings.Repeat("項", 120)} {
		got := fallbackTitle("", project, at)
		if utf8.RuneCountInString(got) > maxFallbackTitleRunes || len(got) > maxFallbackTitleBytes || !validTitle(got) || !utf8.ValidString(got) {
			t.Fatalf("title of %d runes, %d bytes: %q", utf8.RuneCountInString(got), len(got), got)
		}
		if !strings.HasSuffix(got, " work, Nov 17, 2:05 PM") {
			t.Fatalf("date dropped from %q", got)
		}
	}
}

// normalTitle defines when two titles name the same work, so a fallback
// title change must leave it alone.
func TestNormalTitleEqualityUnchanged(t *testing.T) {
	same := [][2]string{
		{"Fix the Login bug.", "fix   the login BUG"},
		{"  (Refactor store)  ", "refactor store"},
		{"```", "```"},
	}
	for _, pair := range same {
		if normalTitle(pair[0]) != normalTitle(pair[1]) {
			t.Errorf("%q and %q no longer compare equal", pair[0], pair[1])
		}
	}
	if normalTitle("```") != "```" || normalTitle("...") != "" || normalTitle("Fix it") == normalTitle("Fix them") {
		t.Fatalf("normalTitle folding changed: %q %q", normalTitle("```"), normalTitle("..."))
	}
}
