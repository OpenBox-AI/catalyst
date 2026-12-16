// Package secrets finds credentials in a prompt or a tool call with the
// existing local scanner (internal/decision) in detect mode: nothing is
// rewritten, and each finding is keyed by a fingerprint of the exact span
// that matched. No function here returns redacted text.
package secrets

import (
	"strings"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// Hit is one secret: its category (a format rule, a gitleaks rule id,
// "secret_assignment" or "entropy") and the exact text that matched. An empty
// Span means the match could not be located in the original text.
type Hit struct {
	Category string
	Span     string
}

var redactor = sync.OnceValue(decision.NewRedactor)

// Detect returns the secrets in text: one scanner pass, aligned with text.
func Detect(text string) []Hit {
	redacted, cats, changed := redactor().RedactText(text)
	if !changed {
		return nil
	}
	return DetectRedacted(text, redacted, cats)
}

// DetectRedacted is Detect over a scanner pass the caller already ran on
// text (the redacted text and categories internal/decision returned), so a
// hook that redacts a body for egress and checks it for safety scans it once.
// The alignment is internal/decision's Spans; a value it cannot locate is
// returned with no Span, and nothing after it.
func DetectRedacted(text, redacted string, cats []string) []Hit {
	spans := decision.Spans(text, redacted, cats)
	hits := make([]Hit, 0, len(spans))
	for _, s := range spans {
		h := Hit{Category: s.Category}
		if s.Located {
			h.Span = text[s.Start:s.End]
		}
		hits = append(hits, h)
	}
	return hits
}

// Grade is the evidence grade of a secret of category, asked of the
// detector that reports it (internal/decision's CategoryGrade): proven when
// it recognises a credential by its format, inferred when it decides from a
// name, a length or entropy (the generic assignment, the entropy pass, the
// gitleaks rules whose secret carries no format anchor). The local rewrite
// and the tool-result note read the same grade. A secret whose span could
// not be recovered is unknown, whatever its category; the check sets that
// itself.
func Grade(category string) check.Grade { return check.Grade(decision.CategoryGrade(category)) }

// digitLed renames the scanner categories whose gitleaks id starts with a
// digit: a rule id's detector suffix must start with a letter (the
// openbox_safety rule_id shape), so "1password-..." is spelled out.
var digitLed = map[string]string{"1password": "onepassword"}

// RuleName is the detector suffix a category reports under: the category
// itself, with a leading digit word spelled out (1password-secret-key becomes
// onepassword-secret-key). The fingerprint keeps the scanner's category.
func RuleName(category string) string {
	for from, to := range digitLed {
		if rest, ok := strings.CutPrefix(category, from); ok {
			return to + rest
		}
	}
	return category
}
