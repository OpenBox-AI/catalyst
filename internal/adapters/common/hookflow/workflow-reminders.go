package hookflow

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// Workflow rules are reminders: Catalyst skips them on every action
// (catalystClasses), so the agent is told them instead, at a session's first
// prompt and whenever they change, and the developer sees their class in
// `openbox rules show --local`. Both read the class through catalystClasses,
// so a rule is listed as a reminder exactly when Catalyst skips it. The agent
// is also told a mixed rule, of which Catalyst checks only what it forbids.

// workflowReminders are the repository and personal rules of the session's
// checkout that Catalyst skips as workflow rules, and the mixed ones of which
// it checks only what they forbid (catalystClass.limit), in a stable order: the
// repository's first, then the developer's, each by label. Nothing is
// reminded when the rules cannot be read; Catalyst then checks or blocks
// every action on its own path.
func workflowReminders(scope constraints.Scope) ([]constraints.RuleReminder, error) {
	return loadWorkflowReminders(scope, nil)
}

func loadWorkflowReminders(scope constraints.Scope, visit func(constraints.ActiveRule, string, catalystClass) string) ([]constraints.RuleReminder, error) {
	home, err := devconfig.Home()
	if err != nil {
		return nil, err
	}
	g := &OrgGate{Scope: scope, Cwd: scope.Checkout}
	source := localcore.FileSource{Home: home, AgentID: scope.AgentID, Repo: localcore.CheckoutRepo(osUserName(), scope.Checkout), RepoRoot: scope.Checkout}
	// The rule files a call that names no path is checked against.
	fs, root, repo, err := g.autonomousSource(source, nil, nil)
	if err != nil {
		return nil, err
	}
	rules, err := fs.AutonomousRules(repo)
	if err != nil {
		return nil, err
	}
	classes := newCatalystClasses(PerCallInput{Rules: rules, ruleCheckout: root}, constraints.State{})
	var out []constraints.RuleReminder
	for _, active := range effectiveActiveRules(rules, constraints.State{}, false) {
		// A prompt has no verified operation. Scoped rules are evaluated on the action.
		if active.Selector != nil || active.Method != constraints.MethodJudged || (active.Source != constraints.SourceRepo && active.Source != constraints.SourcePersonal) {
			continue
		}
		class := classes.of(active)
		if class.class != ruleclass.Workflow && class.limit == "" {
			continue
		}
		i := slices.IndexFunc(rules, func(r orgconstraints.Rule) bool {
			return r.RuleUID == active.UID && ruleSource(r.ScopeType) == active.Source
		})
		label := structuralLabel(active.Label)
		if i < 0 || label == "" {
			continue
		}
		ref := ""
		moment := class.moment
		if class.limit != "" {
			// The rule is still checked, so its duties are already tracked.
			moment = "every_prompt"
		} else if visit != nil {
			ref = visit(active, root, class)
		}
		out = append(out, constraints.RuleReminder{Ref: ref, UID: active.UID, Moment: moment, Label: label, Text: strings.Join(strings.Fields(rules[i].Instruction), " "),
			Paths: active.Scope, Personal: active.Source == constraints.SourcePersonal})
	}
	slices.SortStableFunc(out, func(a, b constraints.RuleReminder) int {
		if a.Personal != b.Personal {
			if a.Personal {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Label, b.Label)
	})
	return out, nil
}

// Rule classes `openbox rules show --local` reports.
const (
	RuleClassAction       = ruleclass.Action
	RuleClassWorkflow     = ruleclass.Workflow
	RuleClassUnclear      = ruleclass.Unclear
	RuleClassUnclassified = "not classified yet"
)

// LocalRuleClass is the class Catalyst applies to a served repository or
// personal rule read from ruleFile: what compilation on this machine said
// (action, workflow or unclear), with a workflow rule that states a
// prohibition shown as unclear because Catalyst checks it on every action.
// A rule with no usable stored class, or of another scope, is not classified
// yet.
func LocalRuleClass(home, ruleFile string, rule orgconstraints.Rule) string {
	return LocalRuleSetting(home, ruleFile, rule).Class
}

// RuleSetting is the classification and effective coverage of a served rule.
type RuleSetting struct {
	Proposal rulechoice.Setting
	rulechoice.Effective
	Class string
}

func LocalRuleSetting(home, ruleFile string, rule orgconstraints.Rule) RuleSetting {
	unclassified := RuleSetting{Class: RuleClassUnclassified}
	var scope string
	switch ruleSource(rule.ScopeType) {
	case constraints.SourceRepo:
		scope = rulefile.ScopeRepo
	case constraints.SourcePersonal:
		scope = rulefile.ScopeUser
	default:
		return unclassified
	}
	active := effectiveActiveRules([]orgconstraints.Rule{rule}, constraints.State{}, false)
	if len(active) != 1 || ruleFile == "" {
		return unclassified
	}
	classes := &catalystClasses{in: PerCallInput{Rules: []orgconstraints.Rule{rule}}, home: home,
		sources: map[string]string{scope: filepath.Clean(ruleFile)}}
	c := classes.of(active[0])
	if c.class == "" {
		unclassified.From, unclassified.Reconfirm = c.from, c.reconfirm
		return unclassified
	}
	s := rulechoice.ProposalFromClass(c.class, c.triggers)
	s.Moment, s.Scope, s.Subject = c.moment, c.scope, c.about
	return RuleSetting{Proposal: c.proposal, Class: c.class, Effective: rulechoice.Effective{Setting: s, From: c.from, Reconfirm: c.reconfirm}}
}

// retoldDetail is the trace detail of a re-tell: the reminder labels the
// agent was told, never their words.
func retoldDetail(reminders []constraints.RuleReminder) map[string]any {
	if len(reminders) == 0 {
		return nil
	}
	labels := make([]string, 0, len(reminders))
	for _, r := range reminders {
		labels = append(labels, r.Label)
	}
	return map[string]any{"reminders": labels, "reminder_fingerprint": constraints.RuleReminderFingerprint(reminders)}
}
