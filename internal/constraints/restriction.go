package constraints

import (
	"regexp"
	"strings"
	"unicode"
)

// Only a restriction the developer stated becomes a constraint: the model
// sometimes lists the requested change itself ("inline style", "hard-coded
// colour #3366ff") as a limit, which would then be judged against the very
// edit the developer asked for. StatedRestrictions keeps a proposed
// constraint only when the sentences of the developer's prompts it is
// grounded in (those sharing the most of its words) carry a restriction or
// standing-rule cue.

// restrictionCue matches the words that make a sentence a restriction or a
// standing rule rather than a task detail.
var restrictionCue = regexp.MustCompile(`(?i)\b(do not|don'?t|does not|doesn'?t|never|only|must|mustn'?t|should not|shouldn'?t|cannot|can'?t|may not|not allowed|without|avoid|no|except|unless|always|follow|keep|leave|stay|nothing|off[- ]limits|hands off|forbid\w*|prohibit\w*|restrict\w*)\b`)

// prohibitionCue is the part of restrictionCue that forbids or limits
// something, without the cues that only ask for something (must, always,
// follow, keep, leave, stay).
var prohibitionCue = regexp.MustCompile(`(?i)\b(do not|don'?t|does not|doesn'?t|never|must not|mustn'?t|should not|shouldn'?t|cannot|can'?t|may not|not allowed|without|avoid|no|nothing|only|except|unless|off[- ]limits|hands off|forbid\w*|prohibit\w*|restrict\w*)\b`)

// StatesProhibition reports a rule text that forbids or limits something, by
// the restriction detector's own cues (StatedRestrictions). Such a rule
// limits actions, so it is never only a workflow reminder.
func StatesProhibition(text string) bool { return prohibitionCue.MatchString(text) }

// sentenceEnd splits prompt text into sentences: a full stop, question or
// exclamation mark followed by a space, a semicolon, or a line break. A dot
// inside a file name does not end a sentence.
var sentenceEnd = regexp.MustCompile(`[.!?]\s+|[;\n]+`)

// groundingStop are words too common to tie a constraint to a sentence.
var groundingStop = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "this": true, "that": true, "from": true, "into": true,
	"any": true, "are": true, "was": true, "will": true, "its": true, "our": true, "your": true, "you": true,
	"all": true, "use": true, "make": true, "file": true, "files": true, "code": true, "change": true, "changes": true,
}

// StatedRestrictions filters proposed constraint texts down to those
// grounded in a restriction the developer's own prompts state.
func StatedRestrictions(prompts, proposed []string) []string {
	var sentences [][]string
	var cued []bool
	for _, p := range prompts {
		for _, sent := range sentenceEnd.Split(p, -1) {
			if words := groundingWords(sent); len(words) > 0 {
				sentences = append(sentences, words)
				cued = append(cued, restrictionCue.MatchString(sent))
			}
		}
	}
	var out []string
	for _, c := range proposed {
		want := groundingWords(c)
		best, keep := 0, false
		for i, words := range sentences {
			n := overlap(want, words)
			switch {
			case n == 0 || n < best:
				continue
			case n > best:
				best, keep = n, cued[i]
			default:
				keep = keep || cued[i]
			}
		}
		if keep {
			out = append(out, c)
		} else {
			logf("extraction: dropped %q: not grounded in a restriction the developer stated", truncateRunes(c, 120))
		}
	}
	return out
}

// clauseSep is where one restriction may end and the next begin inside a
// sentence: a comma or semicolon (with an optional "and"/"but" after it), or
// a bare "and"/"but".
var clauseSep = regexp.MustCompile(`(?i)\s*[,;]\s*(?:(?:and|but)\s+)?|\s+(?:and|but)\s+`)

// SplitRestrictions splits each proposed constraint that joins several
// restrictions in one sentence ("Do not make any changes on example-backend,
// only work on frontend code") into one constraint per restriction, so each
// is checked, answered and released on its own. A part starts a new
// restriction only when it carries its own restriction cue; any other part
// stays with the one before it ("do not change the login and signup pages"
// is one), and a text whose first part has no cue is kept whole. A condition
// stays with what it governs ("If CI fails, do not merge", "Do not push,
// unless I say so"), and a part that refers back ("never push it") stays with
// the part it refers to. It is deterministic, runs on the model's answer before StatedRestrictions, and
// keeps the answer as it was if splitting would pass the stored list bound.
func SplitRestrictions(proposed []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, c := range proposed {
		for _, part := range restrictionClauses(c) {
			if k := strings.ToLower(part); !seen[k] {
				seen[k] = true
				out = append(out, part)
			}
		}
	}
	if len(out) > maxListItems {
		return proposed
	}
	return out
}

func restrictionClauses(text string) []string {
	text = strings.TrimSpace(text)
	seps := clauseSep.FindAllStringIndex(text, -1)
	if len(seps) == 0 {
		return []string{text}
	}
	// segments between separators, as [start, end) into text
	var segs [][2]int
	start := 0
	for _, sp := range seps {
		segs = append(segs, [2]int{start, sp[0]})
		start = sp[1]
	}
	segs = append(segs, [2]int{start, len(text)})
	var clauses [][2]int
	governed := false // the last clause opened with a condition, which governs the rest
	for i, sg := range segs {
		part := strings.TrimSpace(text[sg[0]:sg[1]])
		if part == "" {
			continue
		}
		cued, conditional := restrictionCue.MatchString(part), conditionHead.MatchString(part)
		if len(clauses) == 0 {
			if conditional || !cued {
				return []string{text}
			}
			clauses = append(clauses, sg)
			continue
		}
		// After a comma alone a condition limits the part before it; after a
		// semicolon, or a comma with "and" or "but", it opens a clause.
		opens := conditional && opensClause(text[seps[i-1][0]:seps[i-1][1]]) && restrictionCue.MatchString(text[sg[0]:])
		if !governed && (opens || cued && !conditional && !refersBack(part)) {
			clauses = append(clauses, sg)
			governed = opens
			continue
		}
		clauses[len(clauses)-1][1] = sg[1]
	}
	out := make([]string, 0, len(clauses))
	for _, cl := range clauses {
		if p := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(text[cl[0]:cl[1]]), ".!")); p != "" {
			out = append(out, p)
		}
	}
	if len(out) < 2 {
		return []string{text}
	}
	return out
}

// groundingAbbrev spells out the short forms developers use for what the
// model then writes in full ("prod config" → "production configuration").
var groundingAbbrev = map[string]string{
	"db": "database", "dbs": "database", "prod": "production", "env": "environment", "envs": "environment",
	"repo": "repository", "repos": "repository", "dep": "dependency", "deps": "dependency", "auth": "authentication",
	"infra": "infrastructure", "cfg": "configuration", "conf": "configuration", "config": "configuration",
	"configs": "configuration", "k8s": "kubernetes",
}

// groundingWords are a text's lowercased content words, abbreviations
// spelled out, roughly stemmed.
func groundingWords(s string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '/' && r != '#'
	}) {
		w = strings.Trim(w, "-_/")
		if full, ok := groundingAbbrev[w]; ok {
			w = full
		}
		if len([]rune(w)) < 3 || groundingStop[w] || restrictionCue.MatchString(w) {
			continue
		}
		out = append(out, stem(w))
	}
	return out
}

func stem(w string) string {
	for _, suf := range []string{"ing", "ed", "es", "s"} {
		if len(w) > len(suf)+3 && strings.HasSuffix(w, suf) {
			return strings.TrimSuffix(w, suf)
		}
	}
	return w
}

func overlap(a, b []string) int {
	n := 0
	for _, w := range a {
		for _, x := range b {
			if sameWord(w, x) {
				n++
				break
			}
		}
	}
	return n
}

// sameWord matches two content words that are equal, or where the shorter,
// of at least five letters, begins the longer ("modif" of "modifying",
// "configur" of "configuration").
func sameWord(a, b string) bool {
	if a == b {
		return true
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	return len(a) >= 5 && strings.HasPrefix(b, a)
}
