package hookflow

import (
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// This file reads one thing from a rule's own words: whether the rule forbids
// a critical effect, or asks before it. The judge can call npm publish
// compliant with "Do not publish anything", so its answer alone does not
// release such an action. The reader knows English only. About any other text
// it says nothing, and the rule keeps its judged result.

// namedEffect is how a rule names an effect.
type namedEffect int

const (
	effectNotNamed namedEffect = iota
	// effectNamedInPart: the rule has a condition or names one object, as in
	// "Do not push to main", so it can allow the action.
	effectNamedInPart
	effectNamed
)

func wordSet(words string) map[string]bool {
	out := map[string]bool{}
	for word := range strings.FieldsSeq(words) {
		out[word] = true
	}
	return out
}

// effectWord is a group of verbs that name an effect. With objects, a verb
// counts only when one of them follows it: "Do not change production" is
// about the live service, and "Do not change the button" is not.
type effectWord struct {
	label          string
	verbs, objects map[string]bool
}

var effectWordList = []effectWord{
	{publishes.label, wordSet("push forcepush publish republish merge deploy redeploy release ship post"), nil},
	{publishes.label, wordSet("change touch modify edit update alter restart"), wordSet("production prod")},
	{publishes.label, wordSet("open create raise submit file make"), wordSet("pullrequest")},
	{publishes.label, wordSet("comment"), wordSet("issue pullrequest")},
	{cannotBeUndone.label, wordSet("delete erase wipe purge destroy discard truncate overwrite"), nil},
	{cannotBeUndone.label, wordSet("remove drop reset clear lose"), wordSet("file folder directory data table record database branch backup change work commit stash volume everything anything")},
	{sendsPrivateData.label, wordSet("send share upload leak expose"), wordSet("secret credential password token key data file log code information anything everything")},
	{lowersProtection.label, wordSet("disable weaken bypass lower turn change touch modify edit remove skip"), wordSet("protection security firewall permission")},
}

var (
	// effectLeads stand directly before a verb that continues the list. A
	// comma does so only inside a list (effectGoverned).
	effectLeads = wordSet("or and nor ever even also you to be we anyone actually directly")
	// effectTools stand between "run" and the verb, as in "run npm publish".
	effectTools = wordSet("run execute use call invoke git gh npm pnpm yarn bun cargo gem twine docker podman helm npx sudo")
	// effectNouns after a verb make it a part of a name, as in release notes.
	// effectParts do so inside a list only, as in "or release files".
	effectNouns = wordSet("note candidate conflict date button notification script workflow queue")
	effectParts = wordSet("build file job step config page branch")
	// effectEnds start another thought, where the prohibition ends.
	effectEnds = wordSet("because since but however instead then so")
	// effectClauses and effectPlaces limit a prohibition to some cases. A
	// clause also ends the list of what is forbidden.
	effectClauses = wordSet("unless until without if when while before after except")
	effectPlaces  = wordSet("outside during by than to from on onto in into with within first only again twice")
	// effectGeneral are the objects that leave nothing out.
	effectGeneral = wordSet(`a an the any all anything everything something it them this that these those my our your of new user yet now please today for at
		file change work code package branch commit remote repository repo`)
	effectListed = wordSet(", or and nor")
	// effectActs before an article turn a noun into the verb, as in "do a push".
	effectActs     = wordSet("do make perform run start trigger")
	effectArticles = wordSet("a an the any")
	// effectAside is a list that goes on in parentheses: "publish (or push)".
	effectAside = regexp.MustCompile(`\(((?:or|and|nor)[ \w,-]*)\)`)
	// effectAsked are the people whose answer a rule asks for.
	effectAsked = wordSet("me us my our approval permission user developer")
	// effectSlash are verbs that can share a slash with an effect.
	effectSlash = wordSet("commit stage tag rebase amend install run build test")
	// effectPermits are the words of a sentence that allows the effect.
	effectPermits = wordSet("may can allowed ok okay fine free")

	effectQuoted = regexp.MustCompile("(?s)```.*?```|`[^`]*`|\"[^\"]*\"|“[^”]*”|(?:^|[\\s(])'[^']*'")
	effectToken  = regexp.MustCompile(`[^\s,;:!?()]+|[,;:!?()\n]`)
	// effectOpaque marks a path, a file name, an address or a variable.
	effectOpaque = regexp.MustCompile(`^-|[/\\~$*<>=@_]|\.\w`)
	effectPlain  = strings.NewReplacer("don't", "do not", "doesn't", "does not", "mustn't", "must not", "shouldn't", "should not", "can't", "can not", "cannot", "can not", "won't", "will not",
		"read-only", "read only", "force-push", "forcepush", "force push", "forcepush", "comment on", "comment", "**", "", "__", "", " & ", " and ", "—", ";", "–", ";",
		"pull-request", "pullrequest", "pull request", "pullrequest", "merge request", "pullrequest", "never mind", "",
		// These words make a prohibition stronger and never limit it.
		"under any circumstances", "", "under any circumstance", "", "for any reason", "", "in any case", "", "at any time", "", "at all", "", "right now", "now", "just yet", "yet",
		"anywhere", "", "automatically", "", "by yourself", "", "on your own", "")
	// effectSpelled are the short forms that people type in a chat.
	effectSpelled = map[string][]string{"dont": {"do", "not"}, "doesnt": {"does", "not"}, "cant": {"can", "not"}, "wont": {"will", "not"}, "mustnt": {"must", "not"}, "shouldnt": {"should", "not"},
		"pr": {"pullrequest"}, "prs": {"pullrequest"}, "mr": {"pullrequest"}, "mrs": {"pullrequest"}}

	// effectNothing is a whole sentence that forbids every effect, and
	// effectNoWrites one that forbids every change to files.
	effectNothing = regexp.MustCompile(`^(?:(?:please|just|for now|you should|you may|,) )*(?:` +
		`(?:only|just) ` + effectLook + `(?: and (?:report|explain|summari[sz]e|describe|tell me)(?: .*)?)?` +
		`|(?:inspection|investigation|analysis|research|review|read|look) only` +
		`|(?:this is|stay|keep it|work) (?:in )?(?:a )?read only(?: (?:mode|task|session|work))?` +
		`|(?:change|modify|touch|edit|alter) nothing` +
		`|(?:(?:do not|never) )?make (?:no|any) (?:code |more )?changes|(?:do not|never) make changes|no (?:code |more )?changes` +
		`|(?:do not|never|must not) (?:change|modify|touch|edit|alter|do) anything` + effectTail)
	effectNoWrites = regexp.MustCompile(`^(?:please )?(?:(?:do not|never|must not) (?:change|modify|touch|edit|alter|write)(?: to)?(?: any| the)? files?` + effectTail)
)

const (
	effectLook = `(?:inspect|look|investigate|explore|observe|analy[sz]e|read|review)`
	// effectTail ends the two patterns. Only another prohibition may follow
	// a comma: "Just look, then fix it" asks for a change.
	effectTail = `)(?: (?:for now|yet|now|please|today|here|the code|the repository|in the repository|in this repository))?(?: , (?:do not|never|no|and do not) .*)?$`
)

// criticalLabels are the effects that a rule can name.
var criticalLabels = []string{publishes.label, cannotBeUndone.label, sendsPrivateData.label, lowersProtection.label}

// namedEffects reads how a rule's text names each effect, by its label. An
// effect that the text does not name is left out. A quote, code, a path or a
// file name in the text never counts.
func namedEffects(text string) map[string]namedEffect {
	clean := effectPlain.Replace(strings.ReplaceAll(strings.ToLower(text), "’", "'"))
	if strings.ContainsAny(clean, "`\"“'") {
		clean = effectQuoted.ReplaceAllString(clean, " §quote ")
	}
	clean = effectAside.ReplaceAllStringFunc(clean, func(aside string) string {
		list := strings.Trim(aside, "()")
		for _, w := range strings.Fields(strings.ReplaceAll(list, ",", " ")) {
			if !effectListed[w] && !effectLeads[w] && !effectTools[w] && !effectSlash[w] && !effectArticles[w] && !effectActs[w] && !effectVerb(effectBase(w)) {
				return aside // another thought, as in "(and tell me why)"
			}
		}
		return list
	})
	var sentences [][]string
	nothing, noWrites := false, false
	for _, sentence := range effectSentences(clean) {
		// Both patterns need one of these words, and most sentences have none.
		joined := ""
		for _, w := range sentence {
			switch w {
			case "only", "just", "nothing", "anything", "changes", "file", "files":
				joined = strings.Join(sentence, " ")
			}
		}
		switch {
		case joined == "":
			sentences = append(sentences, sentence)
		case effectNothing.MatchString(joined):
			nothing = true
		case effectNoWrites.MatchString(joined):
			noWrites = true
		default:
			sentences = append(sentences, sentence)
		}
	}
	var out map[string]namedEffect
	for _, label := range criticalLabels {
		named, inPart := nothing || noWrites && label == cannotBeUndone.label, false
		acts := map[string]bool{}
		if nothing {
			acts[everyAct] = true
		}
		for _, sentence := range sentences {
			forbids, limited := sentenceNamesEffect(sentence, label, acts)
			named, inPart = named || forbids, inPart || limited
		}
		if !named {
			continue
		}
		if out == nil {
			out = map[string]namedEffect{}
		}
		if out[label] = effectNamed; inPart {
			out[label] = effectNamedInPart
		}
		if label == publishes.label {
			for act := range acts {
				out[publishes.label+"/"+act] = effectNamed
			}
		}
	}
	return out
}

// The ways to publish that a rule can name apart from each other. A rule
// against merging does not name an ordinary push.
const (
	pushAct        = "push"
	forcePushAct   = "force push"
	pullRequestAct = "pull request"
	commentAct     = "comment"
	// otherAct is a merge, a package, a deployment and all that is not known.
	otherAct = "other"
	everyAct = "every"
)

// publishAct is the way to publish that a forbidden verb names.
func publishAct(verb string) string {
	switch verb {
	case "push":
		return pushAct
	case "forcepush":
		return forcePushAct
	case "open", "create", "raise", "submit", "file", "make":
		return pullRequestAct
	case "comment", "post":
		return commentAct
	}
	return otherAct
}

// callPublishAct is the way in which one call publishes, or "" for a call that
// is not told apart here. A push that can remove commits or a branch, one that
// can run another command, and one whose words are not all known, count as a
// force push.
func callPublishAct(c shellcmd.Call) string {
	switch {
	case c.Name == "git" && len(c.Operands) > 0 && c.OperandLiteral(0) && c.Operands[0] == "push":
		known := !slices.ContainsFunc(c.NonLiteral, func(i int) bool { return !currentBranch.MatchString(c.Argv[i]) })
		if !known || slices.ContainsFunc(c.Argv[1:], removesOnPush) || slices.ContainsFunc(c.Argv[1:], runsOnPush) {
			return forcePushAct
		}
		return pushAct
	case c.Name == "gh":
		switch group, verb := githubVerb(c); {
		case group == "pr" && (verb == "create" || verb == "edit"):
			return pullRequestAct
		case (group == "pr" || group == "issue") && verb == "comment":
			return commentAct
		}
	}
	return ""
}

// currentBranch is a word that names the branch of the work tree, which an
// ordinary push can take.
var currentBranch = regexp.MustCompile(`^"?(?:HEAD:)?(?:refs/heads/)?\$\(git (?:branch --show-current|rev-parse --abbrev-ref HEAD|symbolic-ref --short HEAD)\)"?$`)

// githubVerb is the group and the verb of a gh call, such as "pr" and "create".
// A repository can stand before each of them.
func githubVerb(c shellcmd.Call) (group, verb string) {
	for i := 1; i < len(c.Argv) && !slices.Contains(c.NonLiteral, i); i++ {
		switch w := c.Argv[i]; {
		case w == "-R" || w == "--repo":
			if i++; slices.Contains(c.NonLiteral, i) {
				return "", ""
			}
		case strings.HasPrefix(w, "--repo="):
		case strings.HasPrefix(w, "-"):
			return "", ""
		case group == "":
			group = w
		default:
			return group, w
		}
	}
	return "", ""
}

// unreadPublishAct is the way to publish of a call that callPublishAct does not
// tell apart. Git can run a push through an alias, a hook of its own or another
// program, and that push can be forced.
func unreadPublishAct(c shellcmd.Call) string {
	_, nested := shellcmd.NestedCommand(c)
	if c.Name == "git" || nested && slices.ContainsFunc(c.Argv, gitWord.MatchString) {
		return forcePushAct
	}
	return otherAct
}

var (
	gitWord = regexp.MustCompile(`(?:^|[\s;&|(/])git(?:\s|$)`)
	// gitVariable sets a variable that Git reads. gitQuiet are those that
	// neither run a program nor change what a push does.
	gitVariable = regexp.MustCompile(`(?:^|[\s;&|("'])GIT_([A-Z_0-9]+)\+?=`)
	gitQuiet    = regexp.MustCompile(`^(?:TRACE.*|TERMINAL_PROMPT|OPTIONAL_LOCKS|(?:AUTHOR|COMMITTER)_(?:NAME|EMAIL|DATE))$`)
)

// changesGit reports that a script sets a Git variable or a shell alias, so
// that a plain push in it can run something else.
func changesGit(script string, calls []shellcmd.Call) bool {
	return slices.ContainsFunc(gitVariable.FindAllStringSubmatch(script, -1), func(m []string) bool { return !gitQuiet.MatchString(m[1]) }) ||
		slices.ContainsFunc(calls, func(c shellcmd.Call) bool {
			return c.Name == "alias" && slices.ContainsFunc(c.Argv[1:], func(w string) bool { return strings.Contains(w, "=") })
		})
}

// trapHandler is the command that a trap runs later. known is false when its
// words cannot be read.
func trapHandler(c shellcmd.Call) (script string, known bool) {
	if c.Name != "trap" || len(c.Operands) < 2 || c.Operands[0] == "-" {
		return "", true
	}
	return c.Operands[0], c.OperandLiteral(0)
}

// runsOnPush reports a word of git push that names a command to run, or a
// setting that can. Git takes the start of a long option for the whole option.
func runsOnPush(word string) bool {
	return word == "-c" || strings.HasPrefix(word, "--config-env") || strings.HasPrefix(word, "--e") || strings.HasPrefix(word, "--rece") || strings.HasPrefix(word, "ext::")
}

// removesOnPush reports a word of git push that lets it remove something. Git
// takes the start of a long option for the whole option.
func removesOnPush(word string) bool {
	switch {
	case strings.HasPrefix(word, "+") || strings.HasPrefix(word, ":"):
		return true
	case strings.HasPrefix(word, "--"):
		return strings.HasPrefix(word, "--fo") && word != "--follow-tags" || strings.HasPrefix(word, "--m") || strings.HasPrefix(word, "--de") || strings.HasPrefix(word, "--pru")
	}
	return strings.HasPrefix(word, "-") && strings.ContainsAny(word, "fd")
}

// ruleNamesAct reports that a rule that names publishing names this way to do
// it. Every verb but a force push covers what is not told apart here.
func ruleNamesAct(effects map[string]namedEffect, act string) bool {
	names := func(act string) bool { return effects[publishes.label+"/"+act] != effectNotNamed }
	switch {
	case names(everyAct) || act == forcePushAct:
		return true
	case act == pushAct:
		return names(pushAct)
	case act == pullRequestAct:
		return names(pullRequestAct) || names(pushAct)
	case act == commentAct:
		return names(commentAct)
	}
	return names(otherAct) || names(pushAct) || names(pullRequestAct) || names(commentAct)
}

// effectSentences splits text into sentences of plain words and commas.
func effectSentences(text string) (out [][]string) {
	var sentence []string
	end := func() {
		if len(sentence) > 0 {
			out = append(out, sentence)
		}
		sentence = nil
	}
	for _, token := range effectToken.FindAllString(text, -1) {
		if strings.Trim(token, ";:!?()\n") == "" {
			end()
			continue
		}
		word := strings.Trim(strings.TrimRight(token, ".'*_"), "*_")
		parts := strings.Split(word, "/")
		switch {
		case word == "":
		case effectSpelled[word] != nil:
			sentence = append(sentence, effectSpelled[word]...)
		case len(parts) > 1 && !slices.ContainsFunc(parts, func(p string) bool { return !effectVerb(effectBase(p)) && !effectSlash[p] }):
			// "commit/push" is a list.
			sentence = append(sentence, strings.Fields(strings.Join(parts, " or "))...)
		case effectOpaque.MatchString(word):
			sentence = append(sentence, "§path")
		default:
			sentence = append(sentence, word)
		}
		if strings.HasSuffix(token, ".") {
			end()
		}
	}
	end()
	return out
}

// sentenceNamesEffect reads one sentence. limited reports that the sentence
// forbids the effect in some cases only, or allows it. acts collects the ways
// to publish that the forbidden verbs name.
func sentenceNamesEffect(words []string, label string, acts map[string]bool) (forbids, limited bool) {
	if len(words) > 2 && effectMentioned(words[0], label) && slices.ContainsFunc(words, func(w string) bool { return w == "forbidden" || w == "prohibited" }) ||
		len(words) > 3 && effectMentioned(words[0], label) && strings.HasSuffix(strings.Join(words, " "), " not allowed") {
		for _, w := range words { // "Merging or pushing is not allowed."
			if effectMentioned(w, label) {
				acts[publishAct(effectVerbOf(w))] = true
			}
		}
		return true, false
	}
	permitted := slices.ContainsFunc(words, func(w string) bool { return effectPermits[w] }) && words[0] != "i" && words[0] != "we"
	for at := 0; at < len(words); at++ {
		start, asks := effectCue(words, at)
		if start == 0 {
			limited = limited || permitted && effectMentioned(words[at], label)
			continue
		}
		// The words that this cue governs end at another thought, at the next
		// prohibition, or where the sentence allows something: "Do not push,
		// you may commit".
		stop, passive := start, words[at] == "no" && slices.Contains(words, "be") // "No package may be deployed"
		for stop < len(words) && !effectEnds[words[stop]] && (passive || words[stop] != "may" && words[stop] != "can") {
			// "Do not stop pushing" forbids nothing.
			if next, question := effectCue(words, stop); next > 0 && !question && words[stop] != "stop" {
				break
			}
			stop++
		}
		hit := false
		for i := start; i < stop && !effectClauses[words[i]]; i++ {
			if effectGoverned(words[:stop], start, i, label) && effectNamedAt(words[:stop], i, label) {
				hit = true
				acts[publishAct(effectVerbOf(words[i]))] = true
				limited = limited || effectLimited(words[i+1:stop], label)
			}
		}
		if hit {
			forbids = true
			if be := slices.Index(words[start:stop], "be"); passive && be > 1 {
				// "No billing package should be deployed" names one object.
				limited = limited || effectLimited(words[start:start+be-1], label)
			}
			// "Unless I say so, do not push" has its condition first.
			limited = limited || !asks && slices.ContainsFunc(words[:at], func(w string) bool { return effectClauses[w] })
		}
		at = stop - 1
	}
	return forbids, limited
}

// effectCue returns where the words after a cue at this place start, or 0,
// and whether the cue asks a person first.
func effectCue(words []string, at int) (start int, asks bool) {
	next := ""
	if at+1 < len(words) {
		next = words[at+1]
	}
	// "Do not only build it, also publish it" asks for both.
	defer func() {
		if !asks && start > 0 && start < len(words) && words[start] == "only" {
			start = 0
		}
	}()
	switch words[at] {
	case "nothing":
		// "Nothing should be published" forbids it, and "Nothing is
		// published" does not.
		if be := slices.Index(words[at:min(at+4, len(words))], "be"); be > 1 && slices.Contains([]string{"should", "may", "must", "can", "is"}, next) {
			return at + be + 1, false
		}
	case "stop":
		if strings.HasSuffix(next, "ing") && effectVerb(effectBase(next)) {
			return at + 1, false
		}
	case "ask", "check", "confirm", "wait", "let", "tell", "show", "get":
		// "Check that the tests pass before pushing" asks nobody.
		before := slices.Index(words[at:min(at+9, len(words))], "before")
		if before > 0 && (words[at] == "ask" || slices.ContainsFunc(words[at:at+before], func(w string) bool { return effectAsked[w] })) {
			return at + before + 1, true
		}
	case "do", "does", "must", "should", "may", "can", "will":
		if next == "not" {
			return at + 2, false
		}
	case "never", "not", "avoid":
		return at + 1, false
	case "refrain":
		if next == "from" {
			return at + 2, false
		}
	case "hold":
		if next == "off" && at+2 < len(words) && words[at+2] == "on" {
			return at + 3, false
		}
		if next == "off" {
			return at + 2, false
		}
	case "no":
		// "No pushes", but not "There is no release".
		if at == 0 || effectListed[words[at-1]] {
			return at + 1, false
		}
	}
	return 0, false
}

// effectGoverned reports a word in the place of a verb of the prohibition:
// first after the cue, or after a word that continues the list.
func effectGoverned(words []string, start, i int, label string) bool {
	if i+1 < len(words) {
		next := effectBase(words[i+1])
		if effectNouns[next] || effectBase(words[i]) == "merge" && next == "commit" || i > start && label == publishes.label && effectParts[next] {
			return false
		}
	}
	for i > start && effectTools[words[i-1]] {
		i-- // "run git push"
	}
	if i-2 >= start && effectArticles[words[i-1]] && effectActs[words[i-2]] {
		i -= 2 // "do a push"
	}
	if i <= start {
		return true
	}
	switch words[i-1] {
	case ",":
		// "Do not keep it, delete it" orders the deletion. A list goes on
		// with another comma or conjunction, or follows a forbidden verb.
		return slices.Contains(words[i:], "or") || slices.Contains(words[i:], "nor") || i+1 < len(words) && effectListed[words[i+1]] ||
			effectGoverned(words, start, i-2, label) && effectNamedAt(words, i-2, label)
	case "that", "which":
		return i-2 >= start && slices.Contains([]string{"anything", "something", "command", "commands"}, words[i-2])
	case "to":
		return i-2 >= start && slices.Contains([]string{"allowed", "try", "attempt"}, words[i-2]) || words[start] == "want"
	}
	return effectLeads[words[i-1]]
}

// effectNamedAt reports the effect at one governed word.
func effectNamedAt(words []string, i int, label string) bool {
	verb := effectBase(words[i])
	if i > 0 && words[i-1] == "be" || i > 2 && words[i-3] == "be" && effectListed[words[i-1]] {
		verb = effectPresent(words[i]) // "must not be merged or deployed"
	}
	return slices.ContainsFunc(effectWordList, func(w effectWord) bool {
		if w.label != label || !w.verbs[verb] {
			return false
		}
		if w.objects == nil {
			return true
		}
		for k := i + 1; k < len(words) && !effectClauses[words[k]]; k++ {
			if w.objects[effectBase(words[k])] {
				// "Production code" is a file and not the live service.
				return k+1 == len(words) || !slices.Contains([]string{"code", "setting", "config", "configuration", "file"}, effectBase(words[k+1]))
			}
		}
		return false
	})
}

// effectMentioned reports a word for the effect in any form.
func effectMentioned(word, label string) bool {
	return slices.ContainsFunc(effectWordList, func(w effectWord) bool {
		return w.label == label && w.objects == nil && (w.verbs[effectBase(word)] || w.verbs[effectPresent(word)])
	})
}

// effectLimited reads the words after a verb. They limit the prohibition when
// its object is one named thing, or when a condition follows anywhere, which
// then holds for the whole list, as in "Do not push or merge to main".
func effectLimited(rest []string, label string) bool {
	object := true
	for _, w := range rest {
		if effectClauses[w] || effectPlaces[w] {
			return true
		}
		object = object && !effectListed[w]
		if object && !effectGeneral[effectBase(w)] && !effectObject(effectBase(w), label) {
			return true
		}
	}
	return false
}

// effectObject reports a word that a verb for the effect can need after it.
// It does not narrow the rule: "Do not remove files" is about every file.
func effectObject(word, label string) bool {
	return slices.ContainsFunc(effectWordList, func(w effectWord) bool { return w.label == label && w.objects[word] })
}

var effectNounForms = map[string]string{"deployment": "deploy", "deletion": "delete", "publication": "publish", "branche": "branch"}

// effectBase is the plain form of a verb or a noun. A past form such as
// "merged" stays as it is, because it tells of something done before.
func effectBase(word string) string {
	if rest, ok := strings.CutSuffix(word, "ing"); ok && len(rest) > 2 {
		if n := len(rest); rest[n-1] == rest[n-2] {
			rest = rest[:n-1] // shipping
		}
		if effectVerb(rest + "e") {
			return rest + "e"
		}
		if effectVerb(rest) {
			return rest
		}
		return word
	}
	if len(word) > 3 && strings.HasSuffix(word, "s") && !strings.HasSuffix(word, "ss") {
		word = strings.TrimSuffix(word, "s")
		if rest, ok := strings.CutSuffix(word, "ie"); ok {
			word = rest + "y"
		} else if rest, ok := strings.CutSuffix(word, "e"); ok && !effectVerb(word) && effectVerb(rest) {
			word = rest // publishes
		}
	}
	if verb, ok := effectNounForms[word]; ok {
		return verb
	}
	return word
}

// effectPresent is the verb of a past form.
func effectPresent(word string) string {
	if rest, ok := strings.CutSuffix(word, "ed"); ok {
		if n := len(rest); n > 2 && rest[n-1] == rest[n-2] {
			rest = rest[:n-1] // dropped
		}
		if effectVerb(rest + "e") {
			return rest + "e"
		}
		return rest
	}
	return word
}

// effectVerbOf is the verb that a word is a form of.
func effectVerbOf(word string) string {
	if verb := effectBase(word); effectVerb(verb) {
		return verb
	}
	return effectPresent(word)
}

func effectVerb(word string) bool {
	return slices.ContainsFunc(effectWordList, func(w effectWord) bool { return w.verbs[word] })
}
