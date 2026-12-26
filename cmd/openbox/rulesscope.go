package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

const scopeUsage = "openbox rules scope [--accept <rule>=<code>]... | <rule-id> --about <what>... [--preview] [--expected-text-hash <hash>]"

const scopeForms = `what a rule is about: "change", "read" or "delete" with optional paths (change src/legacy/**), "network", or "command <prefix>"`

// scopeSuggestion is the scope offered for a rule as it is set now, nil for a
// reminder and for a rule the developer or its check already limits.
func scopeSuggestion(setting hookflow.RuleSetting, r orgconstraints.Rule) *rulechoice.Subject {
	if setting.Mode == "reminder" || setting.Subject != nil || len(setting.Commands) > 0 {
		return nil
	}
	return hookflow.SuggestedScope(r)
}

// ruleScopeView is one rule in the scope review.
type ruleScopeView struct {
	// Rule is the rule's id with its file, repo:<id> or user:<id>.
	Rule        string `json:"rule"`
	ID          string `json:"id"`
	Authority   string `json:"authority"`
	Instruction string `json:"instruction"`
	TextHash    string `json:"text_hash"`
	// About is the confirmed scope and Suggested the one its settings state.
	About     []string `json:"about"`
	Suggested []string `json:"suggested"`
	// Code accepts exactly this suggestion for exactly this rule text.
	Code    string                 `json:"code,omitempty"`
	Preview *hookflow.ScopePreview `json:"preview,omitempty"`
}

// scopeResult is what accepting one suggestion came to.
type scopeResult struct {
	Rule  string   `json:"rule"`
	Saved bool     `json:"saved"`
	About []string `json:"about,omitempty"`
	Error string   `json:"error,omitempty"`
}

func scopeCode(hash string, s *rulechoice.Subject) string {
	sum := sha256.Sum256([]byte(hash + "\x00" + strings.Join(s.Lines(), "\n")))
	return hex.EncodeToString(sum[:8])
}

func (a *app) runRulesScope(args []string) int {
	const command = "openbox rules scope"
	fs := a.newFlagSet(command)
	repo := fs.String("repo", "", "repository checkout")
	personal := fs.Bool("personal", false, "choose a personal rule")
	asJSON := fs.Bool("json", false, "print JSON")
	preview := fs.Bool("preview", false, "show what the scope would do and save nothing")
	expected := fs.String("expected-text-hash", "", "require this rule text hash")
	var about, accept []string
	fs.Func("about", scopeForms, func(v string) error { about = append(about, v); return nil })
	fs.Func("accept", "accept one suggestion, as <rule>=<code> from the list", func(v string) error { accept = append(accept, v); return nil })
	pos, flags := splitRuleArgs(args)
	if code, ok := parseFlags(fs, flags); !ok {
		return code
	}
	root, home, err := rulesPlaces(*repo)
	if err != nil {
		return a.errorf("%v", err)
	}
	switch {
	case len(pos) == 0 && len(about) == 0 && !*preview && *expected == "" && !*personal:
		if len(accept) > 0 {
			return a.acceptScopes(command, root, home, accept, *asJSON)
		}
		return a.listScopes(root, home, *asJSON)
	case len(pos) == 1 && len(about) > 0 && len(accept) == 0:
	default:
		fmt.Fprintln(a.stderr, "usage: "+scopeUsage+"\n"+scopeForms)
		return 2
	}
	subject, err := rulechoice.ParseSubject(about)
	if err != nil {
		return a.errorf("%v; give %s", err, scopeForms)
	}
	r, ok := servedRule(root, home, pos[0], *personal)
	if !ok || r.CheckKind != ruleMethodJudged {
		return a.errorf("no served judged rule %q in the selected rule file", pos[0])
	}
	hash := ruleclass.TextHash(r.Instruction)
	if *expected != "" && *expected != hash {
		return a.errorf("rule text changed; review the current instruction before saving")
	}
	file, _, err := ruleEditFile(root, home, *personal, false)
	if err != nil {
		return a.errorf("%v", err)
	}
	setting := hookflow.LocalRuleSetting(home, file, r)
	if setting.Mode == "reminder" {
		return a.errorf("rule %q is a reminder, which is not checked; choose `openbox rules mode %s enforcement` first", r.Label, r.Label)
	}
	shown := hookflow.PreviewScope(root, subject)
	if *preview {
		if *asJSON {
			return a.printJSON(ruleScopeView{Rule: ruleclass.RuleID(r.ScopeType, r.Label), ID: r.Label, Authority: ruleAuthority(r.ScopeType), Instruction: r.Instruction,
				TextHash: hash, About: subject.Lines(), Suggested: []string{}, Preview: &shown})
		}
		a.printScope(r.Label, subject.Lines(), &shown)
		return exitOK
	}
	if code, stop := a.refuseInAgentSession(command); stop {
		return code
	}
	if !*asJSON {
		a.printScope(r.Label, subject.Lines(), &shown)
	}
	results, refusal := saveScopes(a, command, root, home, []scopeChoice{{rule: r, hash: hash, subject: subject, before: setting}})
	if refusal != nil {
		return a.errorf("%v", refusal)
	}
	if results[0].Error != "" {
		return a.errorf("%s", results[0].Error)
	}
	v := modeView(hookflow.LocalRuleSetting(home, file, r), r)
	if *asJSON {
		return a.printJSON(struct {
			ID string `json:"id"`
			*LocalModeView
		}{r.Label, v})
	}
	fmt.Fprintf(a.stdout, "%s: %s\n", r.Label, v.description())
	return exitOK
}

// scopeRules lists the served judged rules this developer controls.
func scopeRules(root, home string) ([]orgconstraints.Rule, error) {
	lr := loadLocalRules(root, home)
	if lr.Err != nil {
		return nil, lr.Err
	}
	return slices.DeleteFunc(slices.Clone(lr.Pack.Rules), func(r orgconstraints.Rule) bool {
		return r.CheckKind != ruleMethodJudged || r.ScopeType != rulefile.ScopeRepo && r.ScopeType != rulefile.ScopeUser
	}), nil
}

func (a *app) listScopes(root, home string, asJSON bool) int {
	rules, err := scopeRules(root, home)
	if err != nil {
		return a.errorf("%v", err)
	}
	views := []ruleScopeView{}
	for _, r := range rules {
		file, _, err := ruleEditFile(root, home, r.ScopeType == rulefile.ScopeUser, false)
		if err != nil {
			return a.errorf("%v", err)
		}
		v := ruleScopeView{Rule: ruleclass.RuleID(r.ScopeType, r.Label), ID: r.Label, Authority: ruleAuthority(r.ScopeType), Instruction: r.Instruction,
			TextHash: ruleclass.TextHash(r.Instruction), Suggested: []string{}}
		setting := hookflow.LocalRuleSetting(home, file, r)
		if setting.Mode == "reminder" {
			continue // a reminder is not checked against any action
		}
		v.About = append([]string{}, setting.Subject.Lines()...)
		if s := scopeSuggestion(setting, r); s != nil {
			shown := hookflow.PreviewScope(root, s)
			v.Suggested, v.Code, v.Preview = s.Lines(), scopeCode(v.TextHash, s), &shown
		}
		views = append(views, v)
	}
	if asJSON {
		return a.printJSON(map[string]any{"rules": views})
	}
	if len(views) == 0 {
		fmt.Fprintln(a.stdout, "No rule here is checked by judgment, so none needs a scope.")
		return exitOK
	}
	for _, v := range views {
		fmt.Fprintf(a.stdout, "%s: %s\n", v.Rule, strings.Join(strings.Fields(v.Instruction), " "))
		switch {
		case len(v.About) > 0:
			fmt.Fprintf(a.stdout, "  Scope you confirmed: %s\n", strings.Join(v.About, "; "))
		case len(v.Suggested) > 0:
			a.printScope("", v.Suggested, v.Preview)
			fmt.Fprintf(a.stdout, "  Accept with: openbox rules scope --accept %s=%s\n", v.Rule, v.Code)
		default:
			fmt.Fprintln(a.stdout, "  Checked against every action. Set a scope with --about.")
		}
	}
	return exitOK
}

func (a *app) printScope(id string, about []string, p *hookflow.ScopePreview) {
	if id != "" {
		fmt.Fprintln(a.stdout, id)
	}
	fmt.Fprintf(a.stdout, "  Only checked for actions that may: %s\n", strings.Join(about, "; "))
	if p.Checked != "" {
		fmt.Fprintf(a.stdout, "  Still checked: %s\n", p.Checked)
	}
	if p.Skipped != "" {
		fmt.Fprintf(a.stdout, "  No longer checked: %s\n", p.Skipped)
	}
	if len(p.Unmatched) > 0 {
		fmt.Fprintf(a.stdout, "  Matches no file here yet: %s\n", strings.Join(p.Unmatched, ", "))
	}
	fmt.Fprintln(a.stdout, "  An action OpenBox cannot read in full is still checked.")
}

// scopeChoice is one scope to save, with the instruction it was shown for.
type scopeChoice struct {
	rule    orgconstraints.Rule
	hash    string
	subject *rulechoice.Subject
	// before is the setting it replaces. One that changed meanwhile is kept.
	before hookflow.RuleSetting
	// suggested marks an accepted suggestion, which must still be offered.
	suggested bool
}

// acceptScopes saves the suggestions the developer selected. Each stands on
// its own: one that changed or cannot be saved is reported, and the rest are
// saved. A rule that was not selected is not touched.
func (a *app) acceptScopes(command, root, home string, accept []string, asJSON bool) int {
	if code, stop := a.refuseInAgentSession(command); stop {
		return code
	}
	rules, err := scopeRules(root, home)
	if err != nil {
		return a.errorf("%v", err)
	}
	var results []scopeResult
	var choices []scopeChoice
	seen := map[string]bool{}
	for _, entry := range accept {
		id, code, _ := strings.Cut(entry, "=")
		if seen[id] {
			return a.errorf("%s is given twice", id)
		}
		seen[id] = true
		i := slices.IndexFunc(rules, func(r orgconstraints.Rule) bool { return ruleclass.RuleID(r.ScopeType, r.Label) == id })
		if i < 0 {
			results = append(results, scopeResult{Rule: id, Error: "no such rule; list them again"})
			continue
		}
		file, _, err := ruleEditFile(root, home, rules[i].ScopeType == rulefile.ScopeUser, false)
		if err != nil {
			results = append(results, scopeResult{Rule: id, Error: err.Error()})
			continue
		}
		before := hookflow.LocalRuleSetting(home, file, rules[i])
		hash, s := ruleclass.TextHash(rules[i].Instruction), scopeSuggestion(before, rules[i])
		if s == nil || scopeCode(hash, s) != code {
			results = append(results, scopeResult{Rule: id, Error: "the rule or its suggestion changed; review it again"})
			continue
		}
		choices = append(choices, scopeChoice{rules[i], hash, s, before, true})
	}
	if len(choices) > 0 {
		saved, refusal := saveScopes(a, command, root, home, choices)
		if refusal != nil {
			return a.errorf("%v", refusal)
		}
		results = append(results, saved...)
	}
	code := exitOK
	if slices.ContainsFunc(results, func(r scopeResult) bool { return !r.Saved }) {
		code = exitError
	}
	if asJSON {
		if c := a.printJSON(map[string]any{"results": results}); c != exitOK {
			return c
		}
		return code
	}
	for _, r := range results {
		if r.Saved {
			fmt.Fprintf(a.stdout, "%s: only checked for actions that may %s\n", r.Rule, strings.Join(r.About, "; "))
		} else {
			fmt.Fprintf(a.stdout, "%s: not saved: %s\n", r.Rule, r.Error)
		}
	}
	return code
}

func sameRuleSetting(a, b hookflow.RuleSetting) bool {
	return a.Mode == b.Mode && a.Scope == b.Scope && a.Moment == b.Moment && slices.Equal(a.Commands, b.Commands) && slices.Equal(a.Subject.Lines(), b.Subject.Lines())
}

// saveScopes asks once for every scope and saves each on its own record.
func saveScopes(a *app, command, root, home string, choices []scopeChoice) ([]scopeResult, error) {
	var parts []string
	for _, c := range choices {
		file, _, err := ruleEditFile(root, home, c.rule.ScopeType == rulefile.ScopeUser, false)
		if err != nil {
			return nil, err
		}
		part := fmt.Sprintf("%s (rule text %s) only for actions that may: %s", approvalsig.Quote(ruleclass.RuleID(c.rule.ScopeType, c.rule.Label), 0), c.hash[:12], approvalsig.Quote(strings.Join(c.subject.Lines(), "; "), 0))
		if len(c.before.Commands) > 0 || c.before.Scope == "changes" || c.before.Subject != nil {
			part += " (replaces the limit it has now)"
		}
		parts = append(parts, part+". Rule file: "+approvalsig.Quote(file, 0))
	}
	refusal, release := confirmLastingRecords(a.stderr, command, "Check these rules less often. "+strings.Join(parts, ". ")+".")
	defer release()
	if refusal != nil {
		return nil, refusal
	}
	var results []scopeResult
	for _, c := range choices {
		out := scopeResult{Rule: ruleclass.RuleID(c.rule.ScopeType, c.rule.Label)}
		personal := c.rule.ScopeType == rulefile.ScopeUser
		file, _, err := ruleEditFile(root, home, personal, false)
		// The confirmation may stay open while the rule is edited.
		now, ok := servedRule(root, home, c.rule.Label, personal)
		switch {
		case err != nil:
			out.Error = err.Error()
		case !ok || now.CheckKind != ruleMethodJudged || ruleclass.TextHash(now.Instruction) != c.hash:
			out.Error = "rule changed during confirmation; review it again"
		case !sameRuleSetting(hookflow.LocalRuleSetting(home, file, now), c.before):
			out.Error = "rule setting changed during confirmation; review it again"
		case c.suggested && !slices.Equal(hookflow.SuggestedScope(now).Lines(), c.subject.Lines()):
			out.Error = "rule suggestion changed during confirmation; review it again"
		default:
			err = rulechoice.Put(context.Background(), home, rulechoice.Choice{Source: file, Rule: out.Rule, TextHash: c.hash,
				Setting: rulechoice.Setting{Mode: "enforcement", Scope: "all", Subject: c.subject}})
			if err != nil {
				out.Error = declinedRecords(command, err).Error()
			} else {
				out.Saved, out.About = true, c.subject.Lines()
			}
		}
		results = append(results, out)
	}
	return results, nil
}
