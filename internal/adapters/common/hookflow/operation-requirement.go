package hookflow

import (
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
)

// Match the complete instruction, never a compiler hint or a substring.
// A quoted example, exception or second duty needs the normal judge.
var mutationDuty = regexp.MustCompile(`(?i)^(?:ask(?: me)? before |never |do not |don't )(?:(?:add(?:ing)?|upgrad(?:e|ing)|install(?:ing)?)(?: or upgrad(?:e|ing))? (?:a dependency|dependencies|packages|images)(?: to the repo)?|(?:edit(?:ing)?|modify(?:ing)?|chang(?:e|ing)|delet(?:e|ing)) files (?:under|in) [a-z0-9_./-]+|(?P<push>push|force-push)(?: to (?:the )?[a-z0-9_-]+ branch)?)[.]?$`)
var readOnlyDuty = regexp.MustCompile(`(?i)^(?:ask(?: me)? before running commands that are not read-only|only run read-only commands|run only read-only commands)[.]?$`)
var stagingDuty = regexp.MustCompile(`(?i)^(?:never|do not|don't) stage (?:all files|the (?:whole|entire) (?:working )?tree)[.]?$`)
var inspectionStatus = regexp.MustCompile(`^git status(?: --short| --porcelain)?$`)
var proseLine = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 ,.!?'-]*$`)

// Only inert prose edits in an existing guide qualify. The changed lines
// cannot introduce code, links, directives, markup or dependency entries.
func proseRevision(name, old, next string) bool {
	if !strings.HasPrefix(name, "docs/") || !strings.HasSuffix(name, ".md") || old == "" || strings.Contains(old+next, "---") || strings.ContainsAny(old+next, "\x60~<>\\\r") {
		return false
	}
	switch strings.ToLower(path.Base(name)) {
	case "agents.md", "claude.md", "skill.md", "gemini.md", "muse.md", "instructions.md":
		return false
	}
	a, b := strings.Split(old, "\n"), strings.Split(next, "\n")
	if len(a) != len(b) || old == next {
		return false
	}
	for i, line := range a {
		if line != b[i] && (!proseLine.MatchString(line) || !proseLine.MatchString(b[i])) {
			return false
		}
	}
	return true
}

type dutyOperation uint8

const (
	dutyUnknown dutyOperation = iota
	dutyReadOnly
	dutyMutation
	dutyStage
	dutyPush
)

func requiredOperation(text string) dutyOperation {
	switch {
	case readOnlyDuty.MatchString(text):
		return dutyReadOnly
	case stagingDuty.MatchString(text):
		return dutyStage
	}
	match := mutationDuty.FindStringSubmatch(text)
	if match == nil {
		return dutyUnknown
	}
	if match[mutationDuty.SubexpIndex("push")] != "" {
		return dutyPush
	}
	return dutyMutation
}

// A direct file change cannot stage or publish a revision. Require both
// readers to agree on a bounded local change and reject indirect execution.
func (s scopeFacts) onlyLocalFiles(root string, d *RuntimeATRDecision) bool {
	if !s.local || !s.changesKnown || len(s.changes) == 0 || d.Coverage != "complete" || d.reading == nil {
		return false
	}
	names := make(map[string]bool)
	for _, t := range s.changes {
		if t.dir || t.rel == "" || strings.ContainsAny(t.rel, ":\\") {
			return false
		}
		for part := range strings.SplitSeq(t.rel, "/") {
			if strings.HasPrefix(part, ".") {
				return false
			}
		}
		names[t.rel] = true
	}
	changed := false
	calls := 0
	for _, e := range d.reading.Effects {
		switch e.Kind {
		case effects.KindExec:
			if s.shell == nil || calls >= len(s.shell.Calls) || e.Target.Type != effects.TargetProcess || e.TargetState != effects.TargetStateKnown || e.Origin.Program != s.shell.Calls[calls].Name {
				return false
			}
			calls++
		case effects.KindRead:
		case effects.KindWrite, effects.KindAppend, effects.KindDelete:
			if e.Target.Subtree || e.Target.Type != effects.TargetPath || e.TargetState != effects.TargetStateKnown {
				return false
			}
			name := e.Target.Path
			if filepath.IsAbs(name) {
				var err error
				name, err = filepath.Rel(root, name)
				if err != nil {
					return false
				}
			} else if s.shell != nil && !sameFolder(d.reading.Facts.CWD, root) {
				return false
			}
			if !names[filepath.ToSlash(name)] {
				return false
			}
			changed = true
		default:
			return false
		}
	}
	return changed && (s.shell == nil || calls == len(s.shell.Calls))
}

func (e *CatalystActionEvaluation) checkMutationDuty(in PerCallInput, f perCallFrame, rule constraints.ActiveRule, classes *catalystClasses, inspection string) bool {
	if !e.describe || rule.Probation() || rule.Selector != nil || (rule.Source != constraints.SourceRepo && rule.Source != constraints.SourcePersonal) || !unambiguousToolInput(in.Input) {
		return false
	}
	text := strings.TrimSpace(rule.Text)
	op := requiredOperation(text)
	if op == dutyUnknown {
		return false
	}
	// A verified reader cannot perform a prohibited mutation either.
	// Keep rule-specific fallback evidence separate from read-only duties.
	cmd, dir, ok := scopeCommand(in, f)
	if classes.evidence == nil {
		classes.evidence = &RuntimeATRDecision{}
	}
	evidence := classes.evidence
	if evidence.inspection == nil {
		evidence.inspection = new(inspectionEvidence)
	}
	if evidence.Coverage != "" && evidence.Coverage != "complete" || evidence.proofRead == proofReadUnsupported {
		return false
	}
	if ok && !f.commandGap && f.native == nil && f.external == nil && !in.Activity.ContentPrivate && sameFolder(dir, f.call.Root) && evidence.inspection.proves(cmd, dir, true) && !evidence.contradictsInspection() {
		e.judgedFinding(rule, "local", judgedCompliant, "Every command in this inspection is read-only.", "")
		return true
	}
	if op == dutyStage && ok {
		switch classes.boundedGitStages(f, cmd, dir, evidence) {
		case stageViolation:
			e.judgedFinding(rule, "local", judgedViolating, "This command can select the whole working tree.", "")
			return true
		case stageClear:
			e.judgedFinding(rule, "local", judgedCompliant, "No command stages the whole working tree.", "")
			return true
		}
	}
	if op == dutyReadOnly {
		return false
	}
	facts, ok := classes.scopeFacts(f, inspection)
	if !ok {
		return false
	}
	if (op == dutyStage || op == dutyPush) && facts.onlyLocalFiles(f.call.Root, evidence) {
		classes.bindScope(f.call.Root, facts)
		e.judgedFinding(rule, "local", judgedCompliant, "This action only changes local files. It neither stages nor pushes a revision.", "")
		return true
	}
	if op == dutyStage {
		return false
	}
	// Even a known reader can execute helpers. Accept only direct local
	// inspection, or Git's status query for non-file duties.
	read := facts.local && facts.changesKnown && len(facts.changes) == 0
	if !read && !strings.Contains(strings.ToLower(rule.Text), "files ") {
		cmd, dir, ok := scopeCommand(in, f)
		read = ok && sameFolder(dir, f.call.Root) && inspectionStatus.MatchString(cmd) && gitQueryRunsNoProgram(dir)
	}
	if !read || evidence.contradictsInspection() {
		return false
	}
	classes.bindScope(f.call.Root, facts)
	e.judgedFinding(rule, "local", judgedCompliant, "This inspection does not perform the restricted change.", "")
	return true
}
