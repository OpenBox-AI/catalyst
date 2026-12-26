package constraints

import (
	"regexp"
	"strings"
)

// A rule is stored, shown and checked on its own, long after the message it
// came from. So a condition stays with what it governs, a part that refers
// back stays with what it refers to, and a text that still cannot be read
// alone, or only notes something already over, is not a rule. These readings
// are deterministic and closed on purpose: a text they do not recognise is
// kept.

// conditionHead matches a text that opens with a condition or an exception.
var conditionHead = regexp.MustCompile(`(?i)^(?:only\s+)?(?:if|when(?:ever)?|unless|until|while|once|before|after|except|without|where|during|in case|as long as)\b`)

// opensClause reports a clauseSep match that starts an independent clause:
// one with a semicolon, or a comma followed by "and" or "but".
func opensClause(sep string) bool {
	sep = strings.TrimSpace(sep)
	return strings.HasPrefix(sep, ";") || strings.HasPrefix(sep, ",") && sep != ","
}

// backReference matches words that point at something named before them: a
// pronoun anywhere, or a possessive close to the restriction's verb.
var backReference = regexp.MustCompile(`(?i)\b(?:it|itself|them|themselves|they|(?:an)?other way|otherwise)\b|^(?:\S+\s+){1,3}(?:its|their)\b`)

func refersBack(part string) bool { return backReference.MatchString(part) }

// pronounObject matches a restriction whose object is only a pronoun. Its
// group is the verb, empty when the cue is the verb ("avoid it"). "Keep it
// under one page" is left out: its limit is in the words after the pronoun
// (keepPronoun has the ones that add none).
var pronounObject = regexp.MustCompile(`(?i)^(?:(?:and|but|so|then|please|also)\s+)*(?:do not|don'?t|never|must not|mustn'?t|should not|shouldn'?t|cannot|can'?t|may not|avoid|only|always)\s+(?:([a-z-]+)\s+)?(?:(?:it|them)\b|(?:this|that|these|those)(?:\W*$|\s+(?:as|again|another|until|unless|in|to|by|for|without|from|on|when|if|yet|now|either)\b))`)

// keepPronoun matches "keep it" or "leave them alone": nothing but a pronoun
// left as it was.
var keepPronoun = regexp.MustCompile(`(?i)^(?:please\s+)?(?:keep|leave)\s+(?:it|them|this|that|these|those)(?:\s+(?:as\s+(?:(?:it|that)\s+)?is|as\s+they\s+are|unchanged|untouched|alone|that way))?\W*$`)

// objectlessVerbs name an action clearly enough without its object: "do not
// push it" still forbids pushing.
var objectlessVerbs = map[string]bool{
	"commit": true, "push": true, "force-push": true, "merge": true, "rebase": true, "tag": true, "deploy": true, "release": true,
	"publish": true, "ship": true, "send": true, "post": true, "submit": true, "upload": true, "install": true, "delete": true,
}

// namedTarget matches a path, a file name, quoted code, or the colon before
// a list: a rule that carries one says what it is about.
var namedTarget = regexp.MustCompile("[/`:]|\\w\\.[A-Za-z]")

// dangling reports a restriction that cannot be understood without the text
// it was taken from: a pronoun for its object ("don't do it another way"), or
// a condition with nothing it governs ("If CI does not pass").
func dangling(text string) bool {
	text = strings.TrimSpace(text)
	if m := pronounObject.FindStringSubmatch(text); m != nil {
		return !objectlessVerbs[strings.ToLower(m[1])] && !namedTarget.MatchString(text)
	}
	if keepPronoun.MatchString(text) {
		return true
	}
	head := conditionHead.FindString(text)
	if head == "" || strings.HasPrefix(strings.ToLower(head), "only") || clauseSep.MatchString(text) {
		return false
	}
	cues := restrictionCue.FindAllString(text[len(head):], -1)
	for _, cue := range cues {
		// "does not" states a fact; any other cue may be the restriction.
		if cue = strings.ToLower(cue); cue != "does not" && cue != "doesn't" && cue != "doesnt" {
			return false
		}
	}
	return len(cues) > 0 || restrictionCue.MatchString(head)
}

var (
	// placeAfter matches the place or recipient a restriction names after its
	// pronoun ("never run it against production"), and letObject what the
	// pronoun may not act on ("do not let it access the database"). Their group
	// is the first word that could name it.
	placeAfter = regexp.MustCompile(`(?i)\b(?:against|in|inside|into|on|onto|to|from|outside|over|through|via|with|at|for)\s+(?:(?:the|an?|any|all|our|your|my)\s+)*([\w-]+)`)
	letObject  = regexp.MustCompile(`(?i)\b(?:let|allow|permit)\s+(?:it|them|this|that|these|those)\s+(?:to\s+)?[\w-]+\s+(?:(?:the|an?|any|all|our|your|my)\s+)*([\w-]+)`)
)

// vagueTargets are the words that name nothing in those places: "in this
// case", "for now", "in any other way".
var vagueTargets = map[string]bool{
	"it": true, "them": true, "this": true, "that": true, "these": true, "those": true, "me": true, "us": true, "you": true,
	"now": true, "again": true, "yet": true, "either": true, "other": true, "another": true, "same": true, "such": true,
	"way": true, "ways": true, "case": true, "cases": true, "time": true, "times": true, "moment": true, "reason": true, "reasons": true,
	"circumstance": true, "circumstances": true, "run": true, "runs": true, "round": true, "step": true, "once": true, "future": true, "behalf": true,
}

// namesTarget reports a dangling restriction that still says what it
// protects: what "it" is may be unclear, but not that production is off limits.
func namesTarget(text string) bool {
	for _, re := range []*regexp.Regexp{placeAfter, letObject} {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			if !vagueTargets[strings.ToLower(m[1])] {
				return true
			}
		}
	}
	return false
}

// unclearAlone reports a restriction that cannot be enforced as written. A
// condition with nothing it governs stays unclear whatever it names.
func unclearAlone(text string) bool {
	return dangling(text) && !(pronounObject.MatchString(strings.TrimSpace(text)) && namesTarget(text))
}

var (
	// approvalNote matches a statement of what an approval covered, and
	// singleUse the words that tie it to one action or moment.
	approvalNote = regexp.MustCompile(`(?i)\b(?:approvals?|permission|authori[sz]ation|go-ahead|consent|allow once)\b.*\b(?:cover(?:s|ed)?|appl(?:y|ies|ied)|extend(?:s|ed)?|(?:is|are|was|were)\s+(?:only\s+)?(?:for|good|valid|limited))\b`)
	singleUse    = regexp.MustCompile(`(?i)\b(?:that|this|the)\s+(?:(?:one|single|exact|same|specific)\s+)?(?:copy|run|round|action|call|command|step|render|edit|commit|push|request|attempt)\b|\b(?:once|one[- ]time|one[- ]off)\b|\baction\s+\d+\b`)
	// finishedStep matches a reminder not to repeat work already done.
	finishedStep = regexp.MustCompile(`(?i)^(?:do not|don'?t|never|avoid)\s+(?:redo|re-do|redoing|repeat|repeating)\b.*\balready\s+(?:made|did|done|finished|completed)\b`)
	// instruction matches the cues that tell the agent what to do or not to
	// do, as opposed to a statement about something.
	instruction = regexp.MustCompile(`(?i)\b(?:do not|don'?t|never|must|mustn'?t|should not|shouldn'?t|cannot|can'?t|may not|avoid|keep|leave|follow|stay|always|ask|get|request|wait|requires?|without|unless|until|before)\b`)
)

// passingNote reports a note about one approval or one finished step. It
// limits nothing the agent does next. A text that also gives an instruction
// of its own is not a note.
func passingNote(text string) bool {
	text = strings.TrimSpace(text)
	if finishedStep.MatchString(text) {
		return true
	}
	if !approvalNote.MatchString(text) || !singleUse.MatchString(text) {
		return false
	}
	for _, sentence := range sentenceEnd.Split(text, -1) {
		for _, part := range clauseSep.Split(sentence, -1) {
			if instruction.MatchString(part) && !refersBack(part) {
				return false
			}
		}
	}
	return true
}

// standaloneRules keeps the proposed rules that say on their own what they
// limit. Passing notes are dropped. unclear are the restrictions that cannot
// be understood alone: shown to the developer, never enforced.
func standaloneRules(proposed []string) (rules, unclear []string) {
	for _, c := range proposed {
		switch {
		case passingNote(c):
			logf("extraction: dropped %q: a note about one approval or finished step", truncateRunes(c, 120))
		case unclearAlone(c):
			logf("extraction: not enforcing %q: it cannot be understood alone", truncateRunes(c, 120))
			unclear = append(unclear, c)
		default:
			rules = append(rules, c)
		}
	}
	return rules, unclear
}

// restrictionSentences are the sentences of a prompt that carry a restriction
// cue. One that cannot be read without the sentence before it (its object is
// a pronoun, or it follows a condition across a semicolon) is kept with it.
func restrictionSentences(text string) []string {
	var out []string
	start, prev := 0, -1            // where this sentence and the one before it start
	kept, afterSemi := false, false // the sentence before ends out; a semicolon ended it
	add := func(end int) {
		sentence := cleanText(text[start:end], MaxConstraintRunes)
		if sentence == "" {
			return
		}
		if !restrictionCue.MatchString(sentence) {
			prev, kept = start, false
			return
		}
		if prev >= 0 && (dangling(sentence) || afterSemi && conditionHead.MatchString(strings.TrimSpace(text[prev:start]))) {
			sentence = cleanText(text[prev:end], MaxConstraintRunes)
			if kept {
				out = out[:len(out)-1]
			}
		} else {
			prev = start
		}
		out, kept = append(out, sentence), true
	}
	for _, sep := range sentenceEnd.FindAllStringIndex(text, -1) {
		add(sep[0])
		start, afterSemi = sep[1], strings.Contains(text[sep[0]:sep[1]], ";")
	}
	add(len(text))
	return out
}
