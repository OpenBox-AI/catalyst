package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Arming and confirming are the developer's alone. Arming is the only way
// a rule leaves probation (a `rules set` that writes active is refused),
// and confirming a would-have-stopped action as real is the only answer
// that counts toward the arming offer; both are refused in a governed agent
// session, and a confirmation is asked out of band. Nothing arms a rule by
// itself: the offer is a suggestion, and chat answers count toward nothing.

// armView is what `openbox rules arm` did.
type armView struct {
	ID       string         `json:"id"`
	File     string         `json:"file"`
	Status   string         `json:"status"`
	Already  bool           `json:"already,omitempty"`
	Text     string         `json:"text"`
	Measured *probationView `json:"probation,omitempty"`
}

// errNotCompiledForArming refuses to arm a rule with no compiled check:
// enforced, it would check nothing, or block at once once compiled.
var errNotCompiledForArming = errors.New("has no compiled check yet; `openbox rules compile --all` compiles it, then arm it")

func (a *app) runRulesArm(args []string) int {
	fs := a.newFlagSet("openbox rules arm")
	personal := fs.Bool("personal", false, "arm a rule of your personal rule file instead of the repository's")
	repoDir := fs.String("repo", "", "the checkout whose rule to arm (default: the current directory)")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	id, rest := splitRuleArgs(args)
	if code, ok := parseFlags(fs, rest); !ok {
		return code
	}
	if len(id) != 1 || fs.NArg() != 0 {
		return a.errorf("usage: openbox rules arm <rule-id> [--personal] [--repo <root>] [--json]")
	}
	if code, stop := a.refuseInAgentSession("openbox rules arm"); stop {
		return code
	}
	root, home, err := rulesPlaces(*repoDir)
	if err != nil {
		return a.errorf("%v", err)
	}
	file, opts, err := ruleEditFile(root, home, *personal, true)
	if err != nil {
		return a.errorf("%v", err)
	}
	// The figures are read before arming, while the rule is still served
	// in probation.
	var measured *probationView
	if r, ok := servedRule(root, home, id[0], *personal); ok && r.Status == statusProbation {
		ruleFile := func(orgconstraints.Rule) string { return file }
		measured = probationOf(a.getenv, home, []orgconstraints.Rule{r}, ruleFile, probationNow())[r.RuleRevisionUID]
	}
	view := armView{ID: id[0], File: file, Status: "active", Measured: measured}
	err = rulelock.Update(rulelock.PathFor(file), func(lock *rulelock.File) error {
		rules, _, err := readOrConvert(file, opts, lock)
		if err != nil {
			return err
		}
		idx := slices.IndexFunc(rules, func(r rulefile.V2Rule) bool { return r.ID == view.ID })
		if idx < 0 {
			return fmt.Errorf("no rule %q in %s", view.ID, file)
		}
		switch status := fileStatus(rules[idx].Status); status {
		case "active":
			view.Already = true
			return nil
		case statusProbation:
		default:
			return fmt.Errorf("rule %q is %s, not in probation; only a rule in probation is armed", view.ID, status)
		}
		parsed, err := rulefile.ParseWith(rulefile.MarshalV2(rules), opts)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(parsed, func(fr rulefile.FileRule) bool { return fr.Label == view.ID })
		if i < 0 {
			return fmt.Errorf("no rule %q in %s", view.ID, file)
		}
		if _, fresh := lock.Lookup(parsed[i]); !fresh {
			return fmt.Errorf("rule %q %w", view.ID, errNotCompiledForArming)
		}
		// Arming writes the status only: the rule's revision and its lock
		// entry stay as they are (the content hash excludes status).
		rules[idx].Status = ""
		var sv setView
		return writeRuleFile(file, rules, false, &sv)
	})
	if err != nil {
		return a.errorf("`openbox rules arm`: %v", err)
	}
	switch {
	case view.Already:
		view.Text = fmt.Sprintf("OpenBox: rule %s is already enforced; nothing was changed.", view.ID)
	default:
		view.Text = fmt.Sprintf("OpenBox: rule %s is armed: from the next call it stops what it would have stopped.", view.ID)
		if measured != nil {
			view.Text += " In probation it was " + strings.TrimPrefix(measured.Text, "in probation; ") + "."
		}
	}
	if *asJSON {
		return a.printJSON(view)
	}
	fmt.Fprintln(a.stdout, view.Text)
	return exitOK
}

// fileStatus is a rule file's status, "active" when it writes none.
func fileStatus(status string) string {
	if status == "" {
		return "active"
	}
	return status
}

// splitRuleArgs separates the positional arguments from the flags, which
// may come before or after them. Every flag of the rule verbs that take
// positional arguments is a boolean or takes its value after "=" or as the
// next argument (such as --repo).
func splitRuleArgs(args []string) (positional, flags []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case slices.Contains([]string{"repo", "when", "command", "expected-text-hash", "about", "accept"}, strings.TrimLeft(arg, "-")) && strings.HasPrefix(arg, "-"):
			flags = append(flags, arg)
			if i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		case strings.HasPrefix(arg, "-"):
			flags = append(flags, arg)
		default:
			positional = append(positional, arg)
		}
	}
	return positional, flags
}

// servedRule is the served rule with id in the repository or personal
// file, as the hook reads it; ok is false when no such rule is served.
func servedRule(root, home, id string, personal bool) (orgconstraints.Rule, bool) {
	lr := loadLocalRules(root, home)
	if lr.Err != nil {
		return orgconstraints.Rule{}, false
	}
	scope := rulefile.ScopeRepo
	if personal {
		scope = rulefile.ScopeUser
	}
	i := slices.IndexFunc(lr.Pack.Rules, func(r orgconstraints.Rule) bool { return r.Label == id && r.ScopeType == scope })
	if i < 0 {
		return orgconstraints.Rule{}, false
	}
	return lr.Pack.Rules[i], true
}

// confirmRealView is what `openbox rules confirm-real` did.
type confirmRealView struct {
	ID      string `json:"id"`
	Action  string `json:"action"`
	Already bool   `json:"already,omitempty"`
	Text    string `json:"text"`
}

// confirmRealCommand is the command the confirmation names.
const confirmRealCommand = "openbox rules confirm-real"

// runRulesConfirmReal is `openbox rules confirm-real <rule-id> <action-id>`:
// the developer confirms that an action a rule in probation would have
// stopped should have been stopped. The answer is a check.label trace row
// (constraints.LabelProbationReal) that counts toward the rule's arming
// offer only. It is asked for out of band first.
func (a *app) runRulesConfirmReal(args []string) int {
	fs := a.newFlagSet(confirmRealCommand)
	personal := fs.Bool("personal", false, "a rule of your personal rule file instead of the repository's")
	repoDir := fs.String("repo", "", "the checkout whose rule it is (default: the current directory)")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	pos, rest := splitRuleArgs(args)
	if code, ok := parseFlags(fs, rest); !ok {
		return code
	}
	if len(pos) != 2 || fs.NArg() != 0 {
		return a.errorf("usage: openbox rules confirm-real <rule-id> <action-id> [--personal] [--repo <root>] [--json]")
	}
	id, action := pos[0], pos[1]
	if code, stop := a.refuseInAgentSession(confirmRealCommand); stop {
		return code
	}
	root, home, err := rulesPlaces(*repoDir)
	if err != nil {
		return a.errorf("%v", err)
	}
	rule, ok := servedRule(root, home, id, *personal)
	if !ok || rule.Status != statusProbation {
		return a.errorf("`%s`: rule %q is not a compiled rule in probation", confirmRealCommand, id)
	}
	if trace.Dir() == "" {
		return a.errorf("`%s`: this run records no trace, so nothing can be confirmed", confirmRealCommand)
	}
	pr := probationRuleOf(rule)
	views := readProbation([]probationRule{pr}, probationNow())
	v := views[pr]
	if v == nil || !v.Measured {
		reason := "the trace cannot be read"
		if v != nil {
			reason = v.NotMeasured
		}
		return a.errorf("`%s`: not measured (%s); nothing was recorded", confirmRealCommand, reason)
	}
	i := slices.IndexFunc(v.all, func(act probationAction) bool { return act.ID == action })
	if i < 0 {
		return a.errorf("`%s`: no action %s that rule %s would have stopped in the retained trace; `openbox rules show --local` lists them", confirmRealCommand, action, id)
	}
	view := confirmRealView{ID: id, Action: action}
	if act := v.all[i]; act.Confirmed {
		view.Already = true
		view.Text = "OpenBox: this action was already confirmed real; nothing was recorded again."
	} else {
		if ok, code := a.confirmDeveloperLasting(confirmRealCommand,
			fmt.Sprintf("confirm that rule %s should have stopped action %s, which counts toward offering to arm it", id, action)); !ok {
			return code
		}
		act := v.all[i]
		label := constraints.CheckLabel{Provider: act.provider, SessionID: act.sessionID, Check: constraints.LabelCheckProbation,
			Rule: rule.RuleUID, Tool: act.Tool, Answer: constraints.AnswerProbationReal, OccurrenceID: action}
		dropped := trace.Dropped()
		constraints.EmitCheckLabel(label)
		if trace.Dropped() != dropped {
			return a.errorf("`%s`: the confirmation could not be written to the trace; nothing was recorded", confirmRealCommand)
		}
		view.Text = fmt.Sprintf("OpenBox: confirmed that rule %s should have stopped this action. It counts toward offering to arm the rule, and toward nothing else.", id)
	}
	if *asJSON {
		return a.printJSON(view)
	}
	fmt.Fprintln(a.stdout, view.Text)
	return exitOK
}
