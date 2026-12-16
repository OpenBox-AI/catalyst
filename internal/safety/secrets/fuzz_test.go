package secrets

import (
	"strings"
	"testing"
)

// FuzzDetect plants a known token in arbitrary text: span recovery never
// panics, every recovered span is in the text, and the planted token is found
// whole or reported with an empty span (which callers treat as unavailable).
func FuzzDetect(f *testing.F) {
	for _, s := range []string{"", "a=b", "token: ", "${OPENBOX_REDACTED_X}", "password=", "\n\n", "ghp_"} {
		f.Add(s, s)
	}
	f.Fuzz(func(t *testing.T, before, after string) {
		text := before + " " + githubToken + " " + after
		hits := Detect(text)
		found := false
		for _, h := range hits {
			if h.Span != "" && !strings.Contains(text, h.Span) {
				t.Fatalf("span %q not in text", h.Span)
			}
			if strings.Contains(h.Span, githubToken) || h.Span == "" {
				found = true
			}
		}
		if !found {
			t.Fatalf("planted token lost: %v", hits)
		}
	})
}
