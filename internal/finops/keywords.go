package finops

// Keyword labelling names the type and activity of automatic work from words
// the ledger already holds: a work item's title and, only under the capture
// gate, the prompt text a job carries. It stores and sends nothing new; it
// only fills a Type or Activity that would otherwise stay General or
// unlabelled. Matching is English, case-folded and whole-word (two-word
// phrases match adjacent words), so "prefix" never reads as "fix". Every
// label it gives stays provisional.

type keywordRule struct {
	label string
	words []string
}

// typeKeywords is in priority order: a specific type wins over the generic
// verbs of feature work, so "add tests for the crash" is a bugfix.
var typeKeywords = []keywordRule{
	{"bugfix", []string{"fix", "fixes", "fixed", "fixing", "bug", "bugs", "error", "errors", "crash", "crashes", "crashed", "crashing"}},
	{"test", []string{"test", "tests", "testing", "spec", "specs", "coverage"}},
	{"docs", []string{"doc", "docs", "documentation", "readme", "explain", "comment", "comments"}},
	{"refactor", []string{"refactor", "refactoring", "rename", "clean up", "cleanup", "simplify", "move"}},
	{"style", []string{"style", "styles", "styling", "format", "formatting", "css", "lint"}},
	{"feature", []string{"add", "adds", "adding", "implement", "implementing", "build", "building", "create", "creating", "support"}},
}

// activityKeywords is in priority order: redoing or reviewing work is named
// before the work it redoes or reviews.
var activityKeywords = []keywordRule{
	{"rework", []string{"redo", "revert", "again", "rework"}},
	{"review", []string{"review", "audit", "check"}},
	{"investigate", []string{"why", "investigate", "debug", "find", "look into", "explore", "understand"}},
	{"test", []string{"test", "tests", "testing"}},
	{"document", []string{"doc", "docs", "documentation", "readme"}},
}

// keywordType is the work type texts name, or "" when none of their words
// does. Words of the project label are ignored: a project named after a
// keyword would otherwise label every date title of its work.
func keywordType(label string, texts ...string) string {
	return keywordLabel(typeKeywords, label, texts)
}

// keywordActivity is the activity texts name, or "".
func keywordActivity(label string, texts ...string) string {
	return keywordLabel(activityKeywords, label, texts)
}

func keywordLabel(rules []keywordRule, label string, texts []string) string {
	ignore := map[string]bool{}
	for _, w := range titleWords(label) {
		ignore[w] = true
	}
	found := map[string]bool{}
	for _, text := range texts {
		words := titleWords(text)
		for i, w := range words {
			if ignore[w] {
				continue
			}
			found[w] = true
			if i+1 < len(words) && !ignore[words[i+1]] {
				found[w+" "+words[i+1]] = true
			}
		}
	}
	for _, r := range rules {
		for _, w := range r.words {
			if found[w] {
				return r.label
			}
		}
	}
	return ""
}

// labelledType reports a type that is neither General ("other") nor unknown.
func labelledType(t string) bool {
	return oneOf(t, "feature", "bugfix", "docs", "style", "refactor", "test")
}

// labelledActivity reports an activity that counts as labelled effort: not
// unknown, mixed, aggregated or empty.
func labelledActivity(a string) bool {
	return oneOf(a, "investigate", "implement", "test", "document", "review", "rework")
}

// typeActivity is the activity work of a type usually is, or "" when the
// type says nothing about it.
func typeActivity(t string) string {
	switch t {
	case "feature", "bugfix", "refactor", "style":
		return "implement"
	case "docs":
		return "document"
	case "test":
		return "test"
	}
	return ""
}

// gatedPrompt is the prompt text keyword labelling may read from a job: its
// context only when capture permitted it, else nothing.
func gatedPrompt(j Job) string {
	if j.EvidencePolicy != "capture_permitted_nonprivate" {
		return ""
	}
	return j.Context
}
