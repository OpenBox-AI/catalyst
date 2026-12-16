package hookflow

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

type windowRuleSet struct {
	name, root string
	rules      []orgconstraints.Rule
	err        error
	private    map[string]bool
}

func loadWindowRuleSets(session, checkout string, prior []orgconstraints.Rule, load func(string) ([]orgconstraints.Rule, error)) []windowRuleSet {
	sets := []windowRuleSet{{name: "session", root: session}}
	if checkout != session {
		sets = append(sets, windowRuleSet{name: "checkout", root: checkout})
	}
	for i := range sets {
		sets[i].rules, sets[i].err = load(sets[i].root)
		sets[i].private = map[string]bool{}
		for _, r := range sets[i].rules {
			sets[i].private[r.RuleUID] = true
		}
	}
	sets[0].rules = slices.Concat(prior, sets[0].rules)
	return sets
}

type windowCheck struct {
	triggerGap   bool
	operationGap bool
	modeKey      string
	owned        bool
	set, root    string
	authored     string
	rule         constraints.ActiveRule
	call         celcheck.Call
}

func (e WorktreeEffect) windowChecks(scope constraints.Scope, s constraints.State, t WorktreeTool, prior []orgconstraints.Rule) []windowCheck {
	sets := e.sets
	if len(sets) == 0 {
		sets = []windowRuleSet{{name: "session", root: scope.Checkout, rules: prior}}
	}
	seen := map[string]bool{}
	var checks []windowCheck
	for _, set := range sets {
		scope.Checkout = set.root
		if e.Window != nil && !e.Window.Single {
			t.Tool = "worktree window"
			t.MCP = nil
			t.Input = nil
		}
		frame := observedRuleFrame(scope, s, t, e.Changes, set.rules)
		in := PerCallInput{Scope: scope, Cwd: set.root, Tool: t.Tool, Input: t.Input, Rules: set.rules, ruleCheckout: set.root}
		classes := newCatalystClasses(in, s)
		for _, rule := range slices.Concat(frame.apply, frame.uncompiled) {
			if seen[rule.UID] || set.name != "session" && rule.Source == constraints.SourceSession {
				continue
			}
			// Post-action file observations cannot attest to a prior payee set.
			if typedTransfer(rule) || constraints.SelectRule(rule, frame.shape).State == constraints.SelectionUnknown {
				seen[rule.UID] = true
				checks = append(checks, windowCheck{operationGap: true, rule: rule, set: set.name, root: set.root})
				continue
			}
			class := classes.of(rule)
			skip, gap := windowApplicability(class, in, frame, e.Window != nil && !e.Window.Single, classes.runStateWrite)
			if skip {
				continue
			}
			scoped := frame.call.ScopedEndpoints(scopeOrAll(rule.Scope))
			if len(scoped.Changes) == 0 && len(e.Changes) > 0 {
				if (len(rule.Scope) > 0 && !slices.Contains(rule.Scope, "**")) || (len(rule.Paths) > 0 && !slices.Contains(rule.Paths, "**")) {
					continue
				}
				scoped = frame.call
				if rule.Method == constraints.MethodExact {
					if checker, err := celcheck.Compile(rule.Expr); err == nil {
						globs := checker.ObservedPathGlobs()
						if len(globs) > 0 && !slices.Contains(globs, "**") {
							continue
						}
						if len(globs) > 0 && !slices.ContainsFunc(globs, func(g string) bool { return g != "**" }) {
							actual := scope
							actual.Checkout = e.evidenceRoot(scope.Checkout)
							scoped = observedRuleFrame(actual, s, t, e.Changes, nil).call
						}
					}
				}
			}
			seen[rule.UID] = true
			authored := rule.Text
			for _, row := range set.rules {
				if row.RuleUID == rule.UID && row.RuleRevisionUID == rule.RevisionUID && ruleSource(row.ScopeType) == rule.Source {
					authored = row.Instruction
					break
				}
			}
			checks = append(checks, windowCheck{triggerGap: gap, modeKey: windowModeKey(class), owned: set.private[rule.UID], set: set.name, root: set.root, rule: rule, call: scoped, authored: authored})
		}
	}
	return checks
}

// A file-write member has no shell command and explicitly declares its
// paths. Check those paths together per owner. The remaining paths cannot
// be paired with any single member's command.
func (item windowCheck) evaluate(e WorktreeEffect) (outcome string, violations []constraints.FileChange, uncertain bool) {
	calls := []celcheck.Call{item.call}
	if w := e.Window; w != nil && !w.Single {
		checker, err := celcheck.Compile(item.rule.Expr)
		if err == nil && checker.ReadsCommand() {
			calls = nil
			owners := map[string]int{}
			for i, ch := range item.call.Changes {
				id := w.DeclaredBy[ch.Path]
				if id == "" {
					uncertain = true
					continue
				}
				idx, ok := owners[id]
				if !ok {
					idx = len(calls)
					owners[id] = idx
					c := item.call
					c.Input.Action.Tool = "Write"
					c.Input.Action.Command = ""
					c.Input.Action.Target = ""
					c.Input.Action.Changes = nil
					c.Changes = nil
					calls = append(calls, c)
				}
				c := &calls[idx]
				c.Changes = append(c.Changes, ch)
				c.Input.Action.Changes = append(c.Input.Action.Changes, item.call.Input.Action.Changes[i])
				c.Input.Action.Target = c.Input.Action.Changes[0].Path
			}
		}
	}
	outcome = celcheck.OutcomeOK
	if uncertain {
		outcome = "not_checked"
	}
	for _, c := range calls {
		res := observedExact(c, item.rule)
		switch {
		case res.Err == nil && res.Outcome() == outcomeBreaks:
			outcome = outcomeBreaks
			violations = append(violations, c.Changes...)
		case outcome == celcheck.OutcomeOK && (res.Err != nil || e.pathGap || slices.ContainsFunc(c.Changes, func(ch constraints.FileChange) bool { return ch.Coverage != constraints.CoverageFull })):
			outcome = "unavailable"
		}
	}
	return outcome, violations, uncertain
}

func (c windowCheck) judgedItem() constraints.JudgedItem {
	r := c.rule
	j := constraints.JudgedItem{UID: r.UID, Revision: r.RevisionUID, Label: r.Label, Text: r.Text, Source: r.Source, RuleSet: c.set}
	if c.owned {
		j.ModeRevision = c.modeKey
		j.OwnerCheckout = c.root
	}
	return j
}

// Current state for earlier private judgements is resolved at the checkout
// that supplied the rule. A same-UID session rule cannot validate it.
func currentJudgedRules(in PerCallInput, state constraints.State, current map[string]constraints.ActiveRule) func(constraints.JudgedItem) (constraints.ActiveRule, bool) {
	owners := map[string]map[string]constraints.ActiveRule{}
	modes := map[string]map[string]string{}
	return func(j constraints.JudgedItem) (constraints.ActiveRule, bool) {
		if j.OwnerCheckout == "" {
			r, ok := current[j.UID]
			return r, ok
		}
		root := j.OwnerCheckout
		if !filepath.IsAbs(root) || filepath.Clean(root) != root {
			return constraints.ActiveRule{}, false
		}
		rules, ok := owners[root]
		if !ok {
			rules = map[string]constraints.ActiveRule{}
			modes[root] = map[string]string{}
			gate := OrgGate{Scope: in.Scope, Cwd: root}
			rows, err := gate.catalystRulesAt(root)
			if err == nil {
				named := in
				named.ruleCheckout = root
				named.Rules = rows
				classes := newCatalystClasses(named, state)
				for _, r := range activeRules(rows, constraints.State{}) {
					c := classes.of(r)
					if r.Method == constraints.MethodJudged && c.class != ruleclass.Workflow {
						rules[r.UID] = r
						modes[root][r.UID] = windowModeKey(c)
					}
				}
			}
			owners[root] = rules
		}
		r, ok := rules[j.UID]
		return r, ok && (j.ModeRevision == "" || j.ModeRevision == modes[root][j.UID])
	}
}

func judgedRuleLabel(r constraints.JudgedItem) string {
	if r.OwnerCheckout != "" {
		return r.Label + " (" + r.RuleSet + " repository " + filepath.Base(r.OwnerCheckout) + ")"
	}
	return r.Label
}

func windowModeKey(c catalystClass) string {
	return constraints.TextHash(strings.Join(append([]string{c.class, c.scope}, c.triggers...), "\x00"))
}

func windowApplicability(c catalystClass, in PerCallInput, frame perCallFrame, group bool, runState func(perCallFrame) string) (skip, gap bool) {
	if c.commandTriggered() {
		if group {
			return false, true
		}
		frame.kind = constraints.CallCommand
	}
	return c.skip(in, frame, "", runState) != "", false
}
