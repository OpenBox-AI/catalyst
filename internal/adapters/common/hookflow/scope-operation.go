package hookflow

import (
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
)

// Confirmations may name an entire command family. Narrow only a complete
// mutation instruction when every invocation is a literal inspection.
// An unknown subcommand, option, redirection or second obligation wins.
var mutationInstruction = regexp.MustCompile(`(?i)^(?:don't |do not |never |ask (?:me )?before )(?:switch(?:ing)? branches(?: or mak(?:e|ing) new ones)?|creat(?:e|ing) (?:new )?branches|stash(?:ing)?(?: or throw(?:ing)? away)? (?:my |the )?(?:uncommitted )?changes|(?:stop(?:ping)?|remov(?:e|ing)|restart(?:ing)?)(?: or remov(?:e|ing))? containers|commit(?:ting)?(?: (?:straight )?to [a-z0-9_-]+)?|push(?:ing)?)(?: without asking(?: me)?)?[.]$`)
var gitQuery = regexp.MustCompile(`^git (?:branch --show-current|stash list|status(?: --short)?|(?:diff(?: HEAD| --stat)?|log(?: --oneline)?(?: -[1-9][0-9]*)?)(?: -- [a-zA-Z0-9_./-]+)?)$`)
var containerQuery = regexp.MustCompile(`^(?:docker|podman)(?: compose)? (?:ps|logs(?: --tail=[0-9]+)?(?: [a-zA-Z0-9_][a-zA-Z0-9_.-]*)?)$`)
var createOnly = regexp.MustCompile("(?i)^(?:don't|do not|never) (?:create|add) (?:new )?(?:markdown |text |source )?files(?: unless I ask(?: for one)?)?[.]$")
var directoryRead = regexp.MustCompile("(?i)^(?:don't|do not|never) (?:open|read) (?:anything|files) (?:in|under) ([a-z0-9_-]+(?:/[a-z0-9_-]+)+)/?(?:, it (?:holds|contains) (?:[a-z]+ )?(?:records|data|files))?[.]$")

func (c *catalystClasses) outsideOperation(f perCallFrame, text string, subject rulechoice.Subject, facts scopeFacts) bool {
	if facts.excludesEffects(subject) {
		return true
	}
	if len(subject.Any) == 0 || !unambiguousToolInput(c.in.Input) {
		return false
	}
	if nativeFileChange(c.in, f) {
		if c.excludesNamedFile(f.call.Root, text, subject, facts) {
			return true
		}
		if !facts.changesKnown || len(facts.changes) == 0 || !createOnly.MatchString(text) {
			return false
		}
		for _, a := range subject.Any {
			if a.Effect != rulechoice.EffectChange {
				return false
			}
		}
		for _, t := range facts.changes {
			if t.id != "file" || t.dir || t.delete {
				return false
			}
		}
		return true
	}
	if len(subject.Any) == 1 && facts.readsKnown && len(facts.reads) > 0 && facts.excludes(subject) {
		a := subject.Any[0]
		if m := directoryRead.FindStringSubmatch(text); m != nil && a.Effect == rulechoice.EffectRead && len(a.Paths) == 1 && a.Paths[0] == m[1]+"/**" {
			id, dir, ok := fileIdentity(f.call.Root, m[1])
			if !ok || (id != "" && !dir) {
				return false
			}
			c.facts = append(c.facts, scopeFileFact(f.call.Root, scopeTarget{id: id, rel: m[1]}))
			return true
		}
	}
	return inspectionOnly(text, subject, facts)
}

func inspectionOnly(text string, subject rulechoice.Subject, facts scopeFacts) bool {
	if facts.shell == nil || !facts.commands || len(facts.shell.Calls) == 0 || !mutationInstruction.MatchString(text) {
		return false
	}
	for _, a := range subject.Any {
		if len(a.Commands) == 0 && a.Effect != rulechoice.EffectChange {
			return false
		}
	}
	queried := false
	for _, call := range facts.shell.Calls {
		if len(call.Redirects) != 0 || !sameFolder(call.Cwd, facts.root) {
			return false
		}
		for _, word := range call.Argv {
			if strings.ContainsAny(word, " \n\t") {
				return false
			}
		}
		line := strings.Join(call.Argv, " ")
		switch {
		case gitQuery.MatchString(line), containerQuery.MatchString(line):
			queried = true
		case line == "cat":
		default:
			return false
		}
	}
	return queried
}

// These single inspections allow no command substitution, variables,
// redirects or option-like path expansion. A glob must have a fixed
// directory prefix. Searching does not establish which files were read.
var searchFiles = regexp.MustCompile(`^grep -[rni]+ "[a-zA-Z0-9_ .-]+"(?: [a-zA-Z0-9_][a-zA-Z0-9_./*-]*)+$`)
var listFiles = regexp.MustCompile(`^find (?:[.]|[a-zA-Z0-9_][a-zA-Z0-9_./-]*)(?: (?:-not )?-(?:name|path) "[a-zA-Z0-9_./*-]+")+ -exec ls(?: -[lad]+)? [{][}] \\;$`)
var readLines = regexp.MustCompile(`^(?:head|tail)(?: -n [0-9]+)? ([a-zA-Z0-9_][a-zA-Z0-9_./-]*)$`)

func inspectionScope(in PerCallInput, root, dir, command string) (scopeFacts, bool) {
	if !sameFolder(root, dir) || !unambiguousToolInput(in.Input) || strings.Contains(command, "..") {
		return scopeFacts{}, false
	}
	out := scopeFacts{changesKnown: true, local: true, root: root}
	if m := readLines.FindStringSubmatch(command); m != nil {
		out.reads, out.readsKnown = readTargets(root, []string{m[1]})
		return out, out.readsKnown
	}
	if listFiles.MatchString(command) {
		return out, true
	}
	if !searchFiles.MatchString(command) {
		return scopeFacts{}, false
	}
	_, paths, _ := strings.Cut(command, "\" ")
	for _, arg := range strings.Fields(paths) {
		prefix, _, glob := strings.Cut(arg, "*")
		if glob && !strings.Contains(prefix, "/") {
			return scopeFacts{}, false
		}
	}
	// No publishing command can appear inside a quoted search pattern.
	out.inspector = "grep"
	return out, true
}
