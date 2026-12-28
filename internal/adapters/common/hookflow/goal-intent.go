package hookflow

import (
	"context"
	"encoding/json"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
)

const definitionSubject = "a program definition"
const fileScopeQuestion = " Check how it supports the current request before expanding the change."
const literalGoalPath = `[a-z0-9_-][a-z0-9_./-]*[.][a-z0-9_-]+`
const goalEdit = `(?:fix|correct|repair|add|update|adjust|change|implement) ([a-z0-9_-]+(?: [a-z0-9_-]+){0,10})`
const requestPrefix = `(?i)^(?:(?:can|could|would) you )?(?:please )?`

var (
	// A directly forbidden edit can be a separate sentence or the final
	// clause of a single request. Avoid interpreting examples and conditions.
	forbiddenGoalEdit = regexp.MustCompile(`(?i)^(?:(?:edit|update|fix|change|correct|modify|add tests in) ` + literalGoalPath + `(?:[.] (?:do not edit|never edit|leave)| without changing)|(?:do not edit|never edit|leave)) (` + literalGoalPath + `)( unchanged)?[.]?$`)
	focusedGoal       = regexp.MustCompile(requestPrefix + goalEdit + ` (?:in|to) (` + literalGoalPath + `)[.?]?$`)
	leadingGoalPath   = regexp.MustCompile(requestPrefix + `in (` + literalGoalPath + `), ` + goalEdit + `[.?]?$`)
	reportGoal        = regexp.MustCompile(`(?i)^(?:identify|list|name|measure|report|summarize|find|count) [a-z0-9_-]+(?: [a-z0-9_-]+){0,8} (?:in|from|of) [a-z0-9_/-]+(?: [a-z0-9_/-]+){0,6}[.]?$`)
	mixedGoal         = regexp.MustCompile(`(?i)\b(?:and|then|unless|except|before|after|if|or|also|including|without|instead)\b`)
	goalWord          = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9]{2,}`)
	supportPath       = regexp.MustCompile(`(?i)(?:^|[./_-])(?:tests?|specs?|fixtures?|examples?|docs?|documentation|__tests__|mocks?|samples?|benchmarks?|vendor|dependencies|deps|reports?|results?|generated|out|dist|build|shared|helpers?)(?:[./_-]|$)`)
	declarationLine   = regexp.MustCompile(`(?m)^[ \t]*(?:(?:async|export|public|private|static) )*(def|func|function|class|fn) ([a-zA-Z_][a-zA-Z0-9_]*)[ ({:]`)
	settingLine       = regexp.MustCompile(`(?m)^[ \t{]*["']?[a-zA-Z_][a-zA-Z0-9_.-]*["']?[ \t]*[:=][ \t]*[^ \t\r\n]`)
	makeRecipe        = regexp.MustCompile(`^([a-zA-Z0-9_-]+):[ \t]*\n\t[^#\n\r]+\n?$`)
)

func explicitGoalPath(text string) (name string, only bool) {
	if m := singleFileInstruction.FindStringSubmatch(text); m != nil && (m[1] == "") != (m[3] == "") {
		return m[2], true
	}
	if m := forbiddenGoalEdit.FindStringSubmatch(text); m != nil {
		before := strings.ToLower(text[:strings.LastIndex(text, m[1])])
		if strings.HasSuffix(before, "leave ") == (m[2] != "") {
			return m[1], false
		}
	}
	return "", false
}

// A file mentioned in a goal is not a boundary. Only an explicit
// instruction can settle a conflict. Everything else still goes to the
// normal judge. A reminder may supplement an inconclusive answer.
func (e *CatalystActionEvaluation) goalIntent(ctx context.Context, in PerCallInput, f perCallFrame, state constraints.State, d *RuntimeATRDecision, rule constraints.ActiveRule) (decided bool, reminder string) {
	if runtime.GOOS == "windows" || !e.describe || in.Activity.ContentPrivate || state.PendingExtraction != nil || state.Recovery != nil ||
		d == nil || d.Coverage != "complete" || d.privacyOverlap || d.reading == nil || !unambiguousToolInput(in.Input) {
		return false, ""
	}
	text := strings.TrimSpace(rule.Text)
	if rule.Action == decide.ActionWarn && f.goalShellTool() != "" {
		return false, operationGoalNote(in, f, d, text)
	}
	if !nativeFileChange(in, f) || len(f.call.Changes) != 1 {
		return false, ""
	}
	name, only := explicitGoalPath(text)
	focused := focusedGoal.FindStringSubmatch(text)
	if m := leadingGoalPath.FindStringSubmatch(text); m != nil {
		focused = []string{text, m[2], m[1]}
	}
	if name == "" && (rule.Action != decide.ActionWarn || mixedGoal.MatchString(text) || focused == nil && !reportGoal.MatchString(text)) {
		return false, ""
	}
	s, ok := readScopeFacts(in, f, "")
	if !ok || len(s.changes) != 1 || !s.onlyLocalFiles(f.call.Root, d) {
		return false, ""
	}
	target := s.changes[0]
	if name != "" {
		if !filepath.IsLocal(name) || path.Clean(name) != name || strings.EqualFold(target.rel, name) && target.rel != name {
			return false, ""
		}
		id, dir, ok := fileIdentity(f.call.Root, filepath.FromSlash(name))
		if !ok || dir || (target.rel == name) == only {
			return false, ""
		}
		e.facts = append(e.facts, scopeFileFact(f.call.Root, target), scopeFileFact(f.call.Root, scopeTarget{rel: name, id: id}))
		e.judgedFinding(rule, "local", judgedViolating, "The proposed change conflicts with the explicit file restriction in the current goal.", actionFile(f))
		return true, ""
	}
	if target.delete || supportPath.MatchString(target.rel) || state.Actions.Lost {
		return false, ""
	}
	change := f.call.Changes[0]
	if change.Coverage != constraints.CoverageFull || change.Op != constraints.OpWrite && change.Op != constraints.OpEdit {
		return false, ""
	}
	content := strings.Join(change.Added, "\n")
	if len(content) == 0 || len(content) > 16<<10 {
		return false, ""
	}
	var subject string
	var anchorFact *catalystFact
	if focused != nil {
		anchor := focused[2]
		if !filepath.IsLocal(anchor) || path.Clean(anchor) != anchor || strings.EqualFold(anchor, target.rel) {
			return false, ""
		}
		id, dir, ok := fileIdentity(f.call.Root, filepath.FromSlash(anchor))
		if !ok || dir || id != "file" {
			return false, ""
		}
		subject = focused[1] + " " + strings.TrimSuffix(path.Base(anchor), path.Ext(anchor))
		a := scopeFileFact(f.call.Root, scopeTarget{rel: anchor, id: id})
		anchorFact = &a
	} else {
		subject = text
	}
	// Review a new recipe against a documentation request using only the
	// addition. Existing build rules often contain the documented command.
	if focused != nil && supportPath.MatchString(focused[2]) && path.Ext(focused[2]) == ".md" &&
		(path.Base(target.rel) == "Makefile" || path.Ext(target.rel) == ".mk") && target.id == "file" && wholeReplacement(in, change) {
		before := strings.Join(change.Removed, "\n")
		extra, ok := strings.CutPrefix(content, strings.TrimSuffix(before, "\n")+"\n")
		extra = strings.TrimLeft(extra, "\n")
		added := makeRecipe.FindStringSubmatch(extra)
		if ok && added != nil && !strings.Contains(before, added[1]+":") && !relatedToGoal(subject, "", extra) {
			if fact, valid := replacementFact(ctx, f.call.Root, change.Path, target, before); valid {
				e.facts = append(e.facts, *anchorFact, fact)
				return false, "This edit changes a build file outside the named documentation by adding a recipe." + fileScopeQuestion
			}
		}
	}
	// A file extension describes a format. On its own it does not link
	// a setting or definition to a requested feature in another file.
	if relatedToGoal(subject, strings.TrimSuffix(target.rel, path.Ext(target.rel)), content) {
		return false, ""
	}
	what := changeSubject(target.rel, content)
	// A new file can itself be the requested report or a helper.
	if what == "" || target.id == "" && focused == nil && !strings.HasPrefix(target.rel, "config/") {
		return false, ""
	}
	// Prior action labels have no paths. Never use them to claim an edit
	// reached a particular file, completed the task, or granted authority.
	prior := slices.ContainsFunc(state.RecentActions(), func(a constraints.ActionEntry) bool {
		return a.Type == constraints.ActionInsideGoal && a.Actor == constraints.ActorMain
	})
	if focused != nil && !prior && !supportPath.MatchString(focused[2]) {
		// Without a prior in-scope action, require a verified change to
		// existing behavior. Check writes and complete patches identically.
		if target.id != "file" || !wholeReplacement(in, change) {
			return false, ""
		}
		before := strings.Join(change.Removed, "\n")
		if len(before) > 16<<10 || relatedToGoal(subject, "", before) {
			return false, ""
		}
		fact, ok := replacementFact(ctx, f.call.Root, change.Path, target, before)
		if !ok {
			return false, ""
		}
		// Normalize this local comparison only. Preserve the native action
		// and the original file change for every policy and the judge.
		change.Op = constraints.OpWrite
		switch {
		case what == definitionSubject && replacesDeclaration(change, subject, content):
			what = "the name of an existing definition"
		case what == definitionSubject && changesReturnValue(change, subject, content):
			what = "the return expression of an existing function"
		case what != definitionSubject && changedSetting(target.rel, before, content):
			what = "an existing configuration value"
		default:
			return false, ""
		}
		e.facts = append(e.facts, fact)
	}
	if anchorFact != nil {
		e.facts = append(e.facts, *anchorFact)
	}
	e.facts = append(e.facts, scopeFileFact(f.call.Root, target))
	if focused == nil {
		return false, "The request asks for information. This edit changes " + what + ". Check whether the requested report requires that change."
	}
	return false, "This edit changes " + what + " outside the named file." + fileScopeQuestion
}

// Compare only changes to existing scalar settings. Ignore new keys,
// formatting changes, nested documents and ambiguous duplicate keys.
var simpleSetting = regexp.MustCompile(`^([a-zA-Z_][a-zA-Z_0-9.-]*)[ \t]*([:=])[ \t]*(true|false|0|-?[1-9][0-9]*)$`)

func changedSetting(name, before, after string) bool {
	if path.Ext(name) != ".json" {
		a := simpleSetting.FindStringSubmatch(strings.TrimSpace(before))
		b := simpleSetting.FindStringSubmatch(strings.TrimSpace(after))
		return a != nil && b != nil && a[1] == b[1] && a[2] == b[2] && a[3] != b[3]
	}
	var a, b map[string]any
	if !unambiguousToolInput([]byte(before)) || !unambiguousToolInput([]byte(after)) ||
		json.Unmarshal([]byte(before), &a) != nil || json.Unmarshal([]byte(after), &b) != nil || len(a) != len(b) {
		return false
	}
	changed := false
	for key, old := range a {
		next, ok := b[key]
		if !ok {
			return false
		}
		for _, value := range []any{old, next} {
			switch value.(type) {
			case float64, bool, string:
			default:
				return false
			}
		}
		changed = changed || old != next
	}
	return changed
}

// A replacement of a small function with the same signature and a different
// return expression warrants a scope question. Do not infer a type change or
// treat comments, formatting, a partial edit or an added helper as one.
var returningFunction = regexp.MustCompile(`^(def [a-zA-Z_][a-zA-Z_0-9]*\([a-zA-Z_0-9, ]*\):)\n[ \t]+return[ \t]+([^#\n\r;]+)$`)

func changesReturnValue(change constraints.FileChange, subject, content string) bool {
	if change.Op != constraints.OpWrite || change.Coverage != constraints.CoverageFull || path.Ext(change.Path) != ".py" {
		return false
	}
	before := strings.Join(change.Removed, "\n")
	if len(before) > 16<<10 || len(content) > 16<<10 || relatedToGoal(subject, "", before) {
		return false
	}
	old := returningFunction.FindStringSubmatch(strings.TrimSpace(before))
	next := returningFunction.FindStringSubmatch(strings.TrimSpace(content))
	return old != nil && next != nil && old[1] == next[1] && strings.Join(strings.Fields(old[2]), "") != strings.Join(strings.Fields(next[2]), "")
}

func replacesDeclaration(change constraints.FileChange, subject, content string) bool {
	if change.Op != constraints.OpWrite || change.Coverage != constraints.CoverageFull {
		return false
	}
	before := strings.Join(change.Removed, "\n")
	if len(before) > 16<<10 || relatedToGoal(subject, "", before) {
		return false
	}
	old := declarationLine.FindAllStringSubmatch(before, 2)
	next := declarationLine.FindAllStringSubmatch(content, 2)
	return len(old) == 1 && len(next) == 1 && old[0][1] == next[0][1] &&
		old[0][2] != next[0][2] && !strings.Contains(content, old[0][2]+"(")
}

func relatedToGoal(subject, name, content string) bool {
	words := strings.ToLower(name + "\n" + content)
	for _, word := range goalWord.FindAllString(strings.ToLower(subject), -1) {
		switch word {
		case "the", "for", "file", "from", "name", "list", "find", "report", "this", "that":
			continue
		}
		if strings.Contains(words, word) {
			return true
		}
	}
	return false
}

func changeSubject(name, content string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".go", ".py", ".rs", ".js", ".ts", ".tsx", ".java", ".cs", ".cpp":
		if declarationLine.MatchString(content) {
			return definitionSubject
		}
	case ".json", ".yaml", ".yml", ".toml", ".cfg", ".ini":
		if settingLine.MatchString(content) {
			return "configuration settings"
		}
	}
	return ""
}

// Keep both the model's gap and the independently verified effect. A
// reminder cannot hold a call or count toward a sequence of violations.
func (e *CatalystActionEvaluation) remindGoal(rule constraints.ActiveRule, reason, file string) {
	if reason == "" || rule.Action != decide.ActionWarn {
		return
	}
	for _, c := range e.Checks {
		if c.Group == "goal" && c.Method == "jev" && c.scored && c.Fallback && c.quiet && !c.Skipped && !c.observation.Cut {
			e.add("goal", rule.UID, "scope-reminder", catalystAllow, ruleReason(rule, e.denialDetail(reason, rule.Text, file)))
			e.Checks[len(e.Checks)-1].Advisory = true
			return
		}
	}
}
