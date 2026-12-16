package systemscan

import (
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

const maxPathBytes = 4096
const maxExcerptBytes = 512

var evidenceRedactor = sync.OnceValue(decision.NewRedactor)

func unsafeDisplayRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}

func displayText(s string) string {
	return strings.Map(func(r rune) rune {
		if unsafeDisplayRune(r) {
			return ' '
		}
		return r
	}, s)
}

func localText(s string, limit int) string {
	redacted, _, _ := evidenceRedactor().RedactText(s)
	text, _ := limitString(displayText(redacted), limit)
	return text
}

func localPath(path string) (string, bool) {
	if path == "" {
		return "", false
	}
	redacted, _, changed := evidenceRedactor().RedactText(path)
	if changed || redacted != path || !filepath.IsAbs(path) || len(path) > maxPathBytes || strings.ContainsFunc(path, unsafeDisplayRune) {
		return "", true
	}
	return filepath.Clean(path), false
}

func findingEvidence(a artifact, match atr.Match) *Evidence {
	return evidenceBuilder(a)(match)
}

// Reuse one full-input redaction across all rules matching this artifact.
func evidenceBuilder(a artifact) func(atr.Match) *Evidence {
	redact := sync.OnceValues(func() (string, bool) {
		text, _, changed := evidenceRedactor().RedactText(a.content)
		return text, changed
	})
	return func(match atr.Match) *Evidence {
		evidence := &Evidence{Mapping: "unavailable"}
		if match.Text == "" {
			return evidence
		}
		// Redact complete input before selecting context: a match may contain only
		// part of a credential whose identifying prefix lies outside the match.
		redacted, changed := redact()
		evidence.Redacted = changed
		rawIndex := strings.Index(a.content, match.Text)
		safeIndex := strings.Index(redacted, match.Text)
		if !match.OriginalText || rawIndex < 0 {
			evidence.Mapping = "normalized"
			if changed {
				return evidence
			}
			text, _, hidden := evidenceRedactor().RedactText(match.Text)
			evidence.Redacted = evidence.Redacted || hidden
			evidence.Excerpt, evidence.Truncated = limitString(displayText(text), maxExcerptBytes)
			return evidence
		}
		if safeIndex < 0 {
			// The matched text itself was removed by redaction.
			return evidence
		}
		evidence.Mapping = "extracted"
		if (a.kind == Instruction || a.kind == Skill) && strings.Count(a.content, match.Text) == 1 {
			evidence.Mapping = "source"
			evidence.Line = 1 + strings.Count(a.content[:rawIndex], "\n")
			evidence.EndLine = evidence.Line + strings.Count(strings.TrimSuffix(match.Text, "\n"), "\n")
		}
		// Keep nearby context without including whole files or unrelated lines.
		start := strings.LastIndex(redacted[:safeIndex], "\n") + 1
		if safeIndex-start > 120 {
			start = safeIndex
		}
		end := safeIndex + len(match.Text)
		if n := strings.IndexByte(redacted[end:], '\n'); n >= 0 {
			end += min(n, 120)
		} else {
			end += min(len(redacted)-end, 120)
		}
		text := displayText(redacted[start:end])
		evidence.Excerpt, evidence.Truncated = limitString(text, maxExcerptBytes)
		return evidence
	}
}
