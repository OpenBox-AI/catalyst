package decision

import (
	"regexp"
	"strings"
	"sync"
)

// Grades a replaced value carries, spelled as internal/safety/check spells
// its Grade: decision may import only client (internal/depguard), so the
// safety checks and the local rewrite convert these strings there.
const (
	GradeProven   = "proven"
	GradeInferred = "inferred"
	GradeUnknown  = "unknown"
)

// CategoryGrade is the evidence grade of a value the detector replaced under
// category, asked of the detectors that report it: proven when they
// recognise a credential by its format (namedPattern.format,
// passDetectors, gitleaksFormat), inferred when they decide from a name,
// a length or entropy, and for a category no detector declares. This is
// the one place the grade is read: internal/safety/secrets.Grade, the
// outbound block, the local rewrite and the tool-result note all ask it.
func CategoryGrade(category string) string {
	if categoryFormats()[category] {
		return GradeProven
	}
	return GradeInferred
}

// categoryFormats maps every category a detector reports to its evidence.
// Two detectors that report one category share its grade only if both are
// formats, so a generic detector never borrows a format's grade.
var categoryFormats = sync.OnceValue(func() map[string]bool {
	m := map[string]bool{}
	add := func(category string, format bool) {
		if prev, ok := m[category]; ok {
			format = format && prev
		}
		m[category] = format
	}
	for _, p := range namedPatterns {
		add(p.category, p.format)
	}
	for _, p := range passDetectors {
		add(p.category, p.format)
	}
	if d := gitleaksDetector(); d != nil {
		for id, r := range d.Config.Rules {
			add(id, gitleaksFormat(r))
		}
	}
	return m
})

// Span is one value a detector pass replaced: its category, its grade, and
// its byte offsets in the original text. A span that is not Located could
// not be aligned with the original; it is graded unknown, carries no
// offsets, and no value after it is located.
type Span struct {
	Category   string
	Grade      string
	Start, End int
	Located    bool
}

var placeholderRE = regexp.MustCompile(`\$\{` + redactedPrefix + `_([A-Z0-9_]+)\}`)

// Spans aligns one detector pass over text (the redacted text and the
// categories Redact or RedactText returned for it) with text, and returns
// every value the pass replaced, in order. The redacted text is split on its
// placeholders and the literal pieces between them are walked through the
// original in order; the original bytes between two pieces are a value. The
// walk stops at the first value it cannot locate, which is returned
// unlocated.
func Spans(text, redacted string, categories []string) []Span {
	var out []Span
	align(text, redacted, categories, func(s Span, _, _ int) { out = append(out, s) })
	return out
}

// Rewrite is redacted with only the values keep accepts still replaced:
// every other value is put back as text had it. A value that cannot be
// located, and everything after it, stays as redacted, because a rewrite
// never guesses the original's bytes. With nothing to put back it returns
// redacted itself.
func Rewrite(text, redacted string, categories []string, keep func(Span) bool) string {
	var b strings.Builder
	last := 0 // how much of redacted has been copied
	align(text, redacted, categories, func(s Span, phStart, phEnd int) {
		if !s.Located || keep(s) {
			return
		}
		b.WriteString(redacted[last:phStart])
		b.WriteString(text[s.Start:s.End])
		last = phEnd
	})
	if last == 0 {
		return redacted
	}
	b.WriteString(redacted[last:])
	return b.String()
}

// align walks redacted's placeholders against text and calls emit for each
// replaced value with the placeholder's offsets in redacted. A placeholder
// the original already held is literal text, not a value: the scanner never
// redacts a value carrying its own prefix. At the first value it cannot
// locate it emits that value unlocated and stops.
func align(text, redacted string, categories []string, emit func(s Span, phStart, phEnd int)) {
	byForm := make(map[string]string, len(categories))
	for _, c := range categories {
		byForm[placeholderForm(c)] = c
	}
	unlocated := func(category string, loc []int) {
		emit(Span{Category: category, Grade: GradeUnknown}, loc[0], loc[1])
	}
	locs := placeholderRE.FindAllStringSubmatchIndex(redacted, -1)
	pos, prevEnd := 0, 0
	for k, loc := range locs {
		form := redacted[loc[2]:loc[3]]
		lit := redacted[prevEnd:loc[0]]
		if !strings.HasPrefix(text[pos:], lit) {
			unlocated(byForm[form], loc)
			return
		}
		pos += len(lit)
		prevEnd = loc[1]
		if ph := redacted[loc[0]:loc[1]]; strings.HasPrefix(text[pos:], ph) {
			pos += len(ph)
			continue
		}
		cat, known := byForm[form]
		if !known {
			unlocated(strings.ToLower(form), loc)
			return
		}
		nextEnd := len(redacted)
		if k+1 < len(locs) {
			nextEnd = locs[k+1][0]
		}
		next := redacted[loc[1]:nextEnd]
		var end int
		switch {
		case pos >= len(text):
			// The original ended before this value: nothing to locate.
			unlocated(cat, loc)
			return
		case k+1 == len(locs):
			end = len(text) - len(next)
			if end <= pos || !strings.HasSuffix(text, next) {
				unlocated(cat, loc)
				return
			}
		case next == "":
			// Two placeholders touch: the boundary between them is unknown.
			unlocated(cat, loc)
			return
		default:
			i := strings.Index(text[pos+1:], next)
			if i < 0 {
				unlocated(cat, loc)
				return
			}
			end = pos + 1 + i
		}
		emit(Span{Category: cat, Grade: CategoryGrade(cat), Start: pos, End: end, Located: true}, loc[0], loc[1])
		pos = end
	}
}

// placeholderForm is the category as the scanner writes it in a placeholder.
func placeholderForm(category string) string {
	b := []byte(category)
	for i, c := range b {
		switch {
		case c >= 'a' && c <= 'z':
			b[i] = c - 32
		case (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_':
		default:
			b[i] = '_'
		}
	}
	return string(b)
}
