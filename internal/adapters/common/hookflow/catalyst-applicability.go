package hookflow

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// Reasons a judged rule is not checked against an action because of its class.
const (
	workflowRuleReason  = "This workflow rule is a reminder for the task, not a check of each action."
	untriggeredRuleNote = "The action is not one of the commands this rule applies to."
	outOfScopeReadNote  = "This rule applies to file changes; the action only reads."
	limitReadNote       = "What this rule forbids is a change; the action only reads."
)

// catalystClass is what compilation said of one judged rule: its class
// ("" when it is not classified) and the command prefixes an action rule is
// limited to.
type catalystClass struct {
	proposal            rulechoice.Setting
	class, subject      string
	triggers            []string
	moment, scope, from string
	reconfirm           bool
	// about is the subject the developer confirmed, if any.
	about *rulechoice.Subject
	// limit is what a mixed rule forbids, when the rest of it is a reminder:
	// only that is judged. Empty when the rule is judged whole.
	limit string
}

// SplitsMixedRules reports whether a rule with this action is split into a
// reminder and what it forbids. A rule that asks or blocks is always checked
// whole.
func SplitsMixedRules(action string) bool { return action == decide.ActionWarn }

// judged is the rule as the judge is asked about it.
func (c catalystClass) judged(rule constraints.ActiveRule) constraints.ActiveRule {
	if c.limit != "" {
		rule.Text = c.limit
	}
	return rule
}

// catalystClasses reads, for the Catalyst pass only, the class of each
// judged rule: a session rule's from its compiled check, a repository or
// personal rule's from this machine's class store. Nothing here reaches
// constraints.Applicable or the other per-call paths. The store is read at
// most once per catalystClasses, which lives for one evaluation, so a class
// compiled since is seen by the next one.
type catalystClasses struct {
	evidence *RuntimeATRDecision
	in       PerCallInput
	state    constraints.State
	home     string
	homeErr  error
	sources  map[string]string
	store    *ruleclass.Snapshot
	model    string
	choices  *rulechoice.Snapshot
	// runState caches runStateWrite for the one call under evaluation.
	runState *string
	// scopes is the use of rule scopes in this evaluation. The rest caches
	// what is proven of its one action (scopeFacts), the files that proof
	// stands on, and how many rules' paths were compared and would leave
	// the rule out.
	scopes                  ruleScopes
	scope                   scopeFacts
	scopeRead, scopeOK      bool
	scopeBound              bool
	facts                   []catalystFact
	pathRules, pathExcluded int
	// skipped is each rule's skip reason, which is asked for twice.
	skipped map[string]string
}

func newCatalystClasses(in PerCallInput, state constraints.State) *catalystClasses {
	home, err := devconfig.Home()
	return &catalystClasses{in: in, state: state, home: home, homeErr: err, sources: map[string]string{}, scopes: currentRuleScopes()}
}

// of is a rule's class. An unclassified rule, an uncompiled one, and any
// entry that cannot be read are "", which keeps today's behaviour.
func (c *catalystClasses) of(rule constraints.ActiveRule) catalystClass {
	switch rule.Source {
	case constraints.SourceSession:
		out, developerSet := c.session(rule.UID)
		if !developerSet && out.class == ruleclass.Workflow && constraints.StatesProhibition(rule.Text) {
			out.class = ruleclass.Unclear
		}
		if out.class == ruleclass.Workflow {
			out.moment = "every_prompt"
		} else {
			out.scope = "all"
		}
		return out
	case constraints.SourceRepo, constraints.SourcePersonal:
		return c.file(rule)
	default:
		return catalystClass{}
	}
}

// session is a session rule's class from its compiled check. A legacy
// advisory constraint is a workflow rule; developerSet reports one the
// developer made advisory themselves.
func (c *catalystClasses) session(uid string) (out catalystClass, developerSet bool) {
	for _, k := range c.state.AllConstraints() {
		if k.UID != uid || k.Released || k.Check == nil {
			continue
		}
		switch k.Check.Kind {
		case constraints.KindAdvisory:
			return catalystClass{class: ruleclass.Workflow}, k.Check.Reason == constraints.DeveloperAdvisoryReason
		case constraints.KindJudged:
			out = storedClass(k.Check.Applicability, k.Check.CommandTriggers)
			if out.class == ruleclass.Workflow && k.Check.Subject == "ui" {
				out.subject = k.Check.Subject
			}
			return out, false
		}
		return catalystClass{}, false
	}
	return catalystClass{}, false
}

func (c *catalystClasses) file(rule constraints.ActiveRule) catalystClass {
	if c.homeErr != nil {
		return catalystClass{}
	}
	i := slices.IndexFunc(c.in.Rules, func(r orgconstraints.Rule) bool {
		return r.RuleUID == rule.UID && ruleSource(r.ScopeType) == rule.Source
	})
	if i < 0 {
		return catalystClass{}
	}
	r := c.in.Rules[i]
	scope := rulefile.ScopeRepo
	if rule.Source == constraints.SourcePersonal {
		scope = rulefile.ScopeUser
	}
	source := c.source(scope)
	if source == "" {
		return catalystClass{}
	}
	if c.store == nil {
		snap := ruleclass.Load(c.home)
		c.store = &snap
		c.model = lms.ResolveDefault(context.Background()).Identity()
	}
	if c.choices == nil {
		snap := rulechoice.Load(c.home)
		c.choices = &snap
	}
	id := ruleclass.RuleID(scope, r.Label)
	entry, _ := c.store.Lookup(ruleclass.Key{Source: source, Rule: id, Text: r.Instruction, Version: lms.RuleCompilePromptVersion})
	// An old model's subject hint must not narrow the current workflow.
	if entry.Model != c.model {
		entry.Subject = ""
	}
	// Compilation alone never turns a prohibition into a reminder.
	if entry.Class == ruleclass.Workflow && constraints.StatesProhibition(rule.Text) {
		entry.Class = ruleclass.Unclear
	}
	proposal := rulechoice.ProposalFromClass(entry.Class, entry.Triggers)
	effective := c.choices.Resolve(source, id, ruleclass.TextHash(r.Instruction), proposal)
	out := catalystClass{subject: entry.Subject, proposal: proposal, class: entry.Class, triggers: effective.Commands, moment: effective.Moment, scope: effective.Scope, from: effective.From, reconfirm: effective.Reconfirm, about: effective.Subject}
	switch effective.Mode {
	case "reminder":
		out.class = ruleclass.Workflow
	case "enforcement":
		// Preserve the public "unclear" classification for untouched rules.
		if effective.From != "proposal" || entry.Class != ruleclass.Unclear {
			out.class = ruleclass.Action
		}
	}
	// A developer's own choice of mode covers the whole rule.
	if effective.From == "proposal" && entry.Work == ruleclass.Workflow && len(out.triggers) == 0 && SplitsMixedRules(rule.Action) {
		if _, limit, ok := constraints.SplitMixedRule(r.Instruction); ok {
			out.limit = limit
		}
	}
	return out
}

// source is the rule file a scope's rules come from, as `openbox rules
// compile` names it: the private repository rule file of the action's
// checkout, or the personal rule file in the OpenBox home.
func (c *catalystClasses) source(scope string) string {
	if path, ok := c.sources[scope]; ok {
		return path
	}
	path := ""
	switch {
	case scope == rulefile.ScopeUser:
		path = filepath.Join(c.home, localcore.UserRuleFile)
	case c.in.ruleCheckout != "":
		if p, err := localcore.PreviewRepoRulePath(c.in.ruleCheckout); err == nil {
			path = p
		}
	}
	if path != "" {
		path = filepath.Clean(path)
	}
	c.sources[scope] = path
	return path
}

// storedClass accepts only a class and prefixes this engine would store.
func storedClass(class string, triggers []string) catalystClass {
	if !ruleclass.Valid(class) {
		return catalystClass{}
	}
	norm, ok := ruleclass.NormalTriggers(triggers)
	if !ok || (len(norm) > 0 && class != ruleclass.Action) {
		return catalystClass{}
	}
	return catalystClass{class: class, triggers: norm}
}

// runStateWrite is, once per evaluation, the judge's evidence sentence when
// the call writes what a later command runs, or "" (runStateWrite).
func (c *catalystClasses) runStateWrite(f perCallFrame) string {
	if c.runState == nil {
		v := runStateWrite(f.call.Changes, c.in.Cwd, c.in.Tool, c.in.Input)
		c.runState = &v
	}
	return *c.runState
}

// commandTriggered reports an action rule limited to command prefixes.
func (c catalystClass) commandTriggered() bool {
	return c.class == ruleclass.Action && len(c.triggers) > 0
}

// skip is why a classified judged rule is not checked against this action,
// or "" when it is: a workflow rule is never checked per action, and an action
// rule with command prefixes is skipped only for a native file read, write,
// edit or search, and for a shell command read in full whose every program is
// one known to run no other command (commandRunsPrefix). An MCP tool, a web
// tool, a sub-agent and any other tool may do what a prefix does, so it is
// checked. So is a write, native or by the shell, that may change what a
// later command runs (runStateWrite): a shell startup file, Go's environment
// settings, a file in a folder on PATH, or git's configuration, hooks and
// attribute drivers. The skipped commands (a plain ls, go build, git's own
// subcommands) run that state on their own account, so it is judged when it
// is written instead.
func (c catalystClass) skip(in PerCallInput, f perCallFrame, inspection string, runState func(perCallFrame) string) string {
	switch {
	case c.class == ruleclass.Workflow:
		return workflowRuleReason
	case c.scope == "changes" && provablyReads(f, inspection):
		return outOfScopeReadNote
	case c.limit != "" && provablyReads(f, inspection) && constraints.ForbidsOnlyChanges(c.limit):
		return limitReadNote
	case !c.commandTriggered():
		return ""
	case f.kind != constraints.CallCommand:
		if nativeFileTool(in.Tool) && runState(f) == "" {
			return untriggeredRuleNote
		}
		return ""
	}
	command, ok := shellcmd.FromToolInput(in.Input)
	if !ok || commandRunsPrefix(command, in.Cwd, c.triggers) || runState(f) != "" {
		return ""
	}
	return untriggeredRuleNote
}

var triggerWord = regexp.MustCompile(`[A-Za-z0-9_-]+`)

// mentionsTrigger reports whether an action shows any sign of a rule's command
// prefixes: its input holds the words of one in order, whatever launches it,
// or the tool, which is not a shell, is named after what the rule is about
// (create_branch). It is no proof of absence: a script file can run a prefix
// without naming it. Only a rule that never holds an action may rely on it.
func mentionsTrigger(in PerCallInput, triggers []string, text string) bool {
	words := triggerWord.FindAllString(string(in.Input), -1)
	if command, ok := shellcmd.FromToolInput(in.Input); ok {
		words = triggerWord.FindAllString(command, -1)
	}
	for _, trigger := range triggers {
		want := triggerWord.FindAllString(trigger, -1)
		for _, word := range words {
			if len(want) > 0 && strings.EqualFold(word, want[0]) {
				want = want[1:]
			}
		}
		if len(want) == 0 {
			return true
		}
	}
	_, name, ok := check.SplitMCP(in.Tool)
	if !ok {
		return false
	}
	about := strings.ToLower(text + " " + strings.Join(triggers, " "))
	return slices.ContainsFunc(triggerWord.FindAllString(strings.ReplaceAll(name, "_", " "), -1), func(word string) bool {
		return len(word) > 3 && strings.Contains(about, strings.ToLower(word))
	})
}

// nativeFileTool reports a coding tool's own file read, write, edit or
// search tool, by the names Claude Code, Codex and Muse give them. It runs
// no command.
func nativeFileTool(tool string) bool {
	switch tool {
	case "Read", "NotebookRead", "Grep", "Glob", "LS", "Write", "Edit", "MultiEdit", "NotebookEdit", "apply_patch",
		"read_file", "write_file", "create_file", "edit_file", "multi_edit", "patch_file", "search", "glob", "grep":
		return true
	}
	return false
}

// maxPrefixDepth bounds the nesting a command is read through (a
// substitution inside find -exec inside watch); deeper counts as running a
// prefix.
const maxPrefixDepth = 4

// commandRunsPrefix reports whether a shell command may run one of the
// command prefixes. It may not only when the parser read it in full, it
// sets no variable that can change which program runs (shellcmd.InertVar),
// and each call is either a launcher whose commands are read in full
// (find -exec, watch, parallel, cmd /c: shellcmd.NestedCommand) and run no
// prefix in turn, or a program that runs no other command as invoked
// (shellcmd.RunsOnlyItself) and is not a prefix. Every other program counts
// as running a prefix: a list of the programs that launch commands
// (interpreters, terminal multiplexers, schedulers, editors, build runners)
// is never complete, and a miss would skip the rule unjudged.
func commandRunsPrefix(command, cwd string, prefixes []string) bool {
	home, _ := os.UserHomeDir()
	r := prefixReader{home: home, prefixes: prefixes}
	return r.runs(shellcmd.Parse(command, cwd, home), nil, 0)
}

type prefixReader struct {
	home     string
	prefixes []string
}

// runs reads p, a command line that nested runs when it is not nil.
func (r prefixReader) runs(p shellcmd.Parsed, nested *shellcmd.Nested, depth int) bool {
	if p.Unavailable || depth > maxPrefixDepth {
		return true
	}
	for _, v := range p.Vars {
		if !shellcmd.InertVar(v.Name) {
			return true
		}
	}
	for _, call := range p.Calls {
		if len(call.Argv) == 0 {
			continue
		}
		if nested != nil && nested.Foreign(call) {
			return true
		}
		for _, prefix := range r.prefixes {
			if callRunsPrefix(call, strings.Fields(prefix)) {
				return true
			}
		}
		for _, substituted := range call.Substitutions {
			for _, sub := range substituted {
				if r.runs(shellcmd.Parse(sub, call.Cwd, r.home), nil, depth+1) {
					return true
				}
			}
		}
		if n, ok := shellcmd.NestedCommand(call); ok {
			if !n.Readable || !shellcmd.RunsAsNamed(call) {
				return true
			}
			for _, script := range n.Scripts {
				if r.runs(shellcmd.Parse(n.Reading(script), call.Cwd, r.home), &n, depth+1) {
					return true
				}
			}
			continue
		}
		if !shellcmd.RunsOnlyItself(call) {
			return true
		}
	}
	return false
}

// callRunsPrefix matches the program by its normal name and the prefix's
// other words, in order, among the call's arguments, so options between them
// ("git -C repo push") still match, and a word that cannot be read may be
// any of them. A git call whose subcommand is read is not a prefix naming
// another subcommand ("git push" is not `git commit -m "$msg"`): whether such
// a call runs the prefix all the same (an alias, -c) is for
// shellcmd.RunsOnlyItself to say.
func callRunsPrefix(call shellcmd.Call, words []string) bool {
	if len(words) == 0 || shellcmd.NormalName(words[0]) != call.Name {
		return false
	}
	rest := words[1:]
	if call.Name == "git" && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") &&
		len(call.Operands) > 0 && call.OperandLiteral(0) && call.Operands[0] != rest[0] {
		return false
	}
	for i := 1; i < len(call.Argv) && len(rest) > 0; i++ {
		if slices.Contains(call.NonLiteral, i) || call.Argv[i] == rest[0] {
			rest = rest[1:]
		}
	}
	return len(rest) == 0
}
