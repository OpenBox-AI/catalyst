package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

const modeUsage = "openbox rules mode <rule-id> reminder --when every-prompt|first-change | enforcement [--changes-only] [--command <prefix>]... | --suggested"
const prohibitionReminder = "This rule forbids something; as a Reminder it is reminded, not checked."

// LocalModeView is the effective setting shared by the Rules list and editor.
type LocalModeView struct {
	Mode              string   `json:"mode"`
	Moment            string   `json:"moment"`
	Scope             string   `json:"scope"`
	Commands          []string `json:"commands"`
	ChosenBy          string   `json:"chosen_by"`
	Reconfirm         bool     `json:"reconfirm"`
	TextHash          string   `json:"text_hash"`
	StatesProhibition bool     `json:"states_prohibition"`
	// About is the confirmed scope, SuggestedAbout the one the rule's own
	// settings state, and ScopeReview that this version uses scopes.
	About          []string `json:"about,omitempty"`
	SuggestedAbout []string `json:"suggested_about,omitempty"`
	ScopeReview    bool     `json:"scope_review,omitempty"`
}

func modeView(s hookflow.RuleSetting, r orgconstraints.Rule) *LocalModeView {
	v := &LocalModeView{Mode: s.Mode, Moment: s.Moment, Scope: s.Scope, Commands: append([]string{}, s.Commands...), ChosenBy: "suggested", Reconfirm: s.Reconfirm, TextHash: ruleclass.TextHash(r.Instruction), StatesProhibition: constraints.StatesProhibition(r.Instruction)}
	if s.From == "choice" {
		v.ChosenBy = "developer"
	}
	if v.Mode == "" {
		v.Mode = "enforcement"
		v.Scope = "all"
	}
	v.ScopeReview, v.About, v.SuggestedAbout = true, s.Subject.Lines(), hookflow.SuggestedScope(r).Lines()
	return v
}

func (v *LocalModeView) description() string {
	detail := v.Moment + v.Scope
	if len(v.Commands) > 0 {
		detail += "; commands: " + strings.Join(v.Commands, ", ")
	}
	if len(v.About) > 0 {
		detail += "; only for actions that may: " + strings.Join(v.About, "; ")
	}
	text := fmt.Sprintf("Mode: %s (%s, %s)", v.Mode, detail, v.ChosenBy)
	if v.Reconfirm {
		text += "; re-confirm"
	}
	if v.Mode == "reminder" && v.StatesProhibition {
		text += "\n" + prohibitionReminder
	}
	return text
}

func (a *app) runRulesMode(args []string) int {
	const command = "openbox rules mode"
	if code, stop := a.refuseInAgentSession(command); stop {
		return code
	}
	fs := a.newFlagSet(command)
	repo := fs.String("repo", "", "repository checkout")
	personal := fs.Bool("personal", false, "choose a personal rule")
	asJSON := fs.Bool("json", false, "print the effective mode as JSON")
	suggested := fs.Bool("suggested", false, "use the compiler suggestion")
	when := fs.String("when", "", "every-prompt or first-change")
	changes := fs.Bool("changes-only", false, "check only changes")
	expected := fs.String("expected-text-hash", "", "require this rule text hash")
	var commands []string
	fs.Func("command", "a command prefix to check", func(v string) error { commands = append(commands, v); return nil })
	pos, flags := splitRuleArgs(args)
	if code, ok := parseFlags(fs, flags); !ok {
		return code
	}
	setting := rulechoice.Setting{}
	switch {
	case *suggested && len(pos) == 1 && *when == "" && !*changes && len(commands) == 0:
	case !*suggested && len(pos) == 2:
		setting.Mode = pos[1]
		switch *when {
		case "every-prompt":
			setting.Moment = "every_prompt"
		case "first-change":
			setting.Moment = "first_change"
		case "":
		default:
			fmt.Fprintln(a.stderr, modeUsage)
			return 2
		}
		if *changes {
			setting.Scope = "changes"
		} else if setting.Mode == "enforcement" {
			setting.Scope = "all"
		}
		setting.Commands = commands
	default:
		fmt.Fprintln(a.stderr, modeUsage)
		return 2
	}
	if !*suggested && !rulechoice.Valid(setting) {
		fmt.Fprintln(a.stderr, modeUsage)
		return 2
	}
	root, home, err := rulesPlaces(*repo)
	if err != nil {
		return a.errorf("%v", err)
	}
	r, ok := servedRule(root, home, pos[0], *personal)
	if !ok || r.CheckKind != ruleMethodJudged {
		return a.errorf("no served judged rule %q in the selected rule file", pos[0])
	}
	file, _, err := ruleEditFile(root, home, *personal, false)
	if err != nil {
		return a.errorf("%v", err)
	}
	hash := ruleclass.TextHash(r.Instruction)
	if *expected != "" && *expected != hash {
		return a.errorf("rule text changed; review the current instruction before saving")
	}
	id := ruleclass.RuleID(r.ScopeType, r.Label)
	if *suggested {
		setting = hookflow.LocalRuleSetting(home, file, r).Proposal
	}
	target := setting.Mode + " " + setting.Scope + setting.Moment
	if setting.Mode == "" {
		target = "usual checks on all actions"
	}
	if len(setting.Commands) > 0 {
		target += fmt.Sprintf(" on %d command prefix(es)", len(setting.Commands))
	}
	if *suggested {
		target = "use suggestion (" + target + ")"
	}
	reason := fmt.Sprintf("Change to %s for %s (rule text %s).", target, approvalsig.Quote(id, 60), hash[:12])
	if len(setting.Commands) > 0 {
		reason += " Commands: " + approvalsig.Quote(strings.Join(setting.Commands, ", "), 0) + "."
	}
	if hookflow.LocalRuleSetting(home, file, r).Subject != nil {
		reason += " This removes the scope you confirmed."
	}
	reason += " Rule file: " + approvalsig.Quote(file, 0)
	refusal, release := confirmLastingRecords(a.stderr, command, reason)
	defer release()
	if refusal != nil {
		return a.errorf("%v", refusal)
	}
	// Confirmation may stay open while an editor saves new instructions or a
	// compiler proposes different coverage. Ask again for that new decision.
	current, ok := servedRule(root, home, pos[0], *personal)
	if !ok || current.CheckKind != ruleMethodJudged || ruleclass.TextHash(current.Instruction) != hash {
		return a.errorf("rule changed during confirmation; review it again")
	}
	if *suggested {
		now := hookflow.LocalRuleSetting(home, file, current).Proposal
		if !rulechoice.SameSetting(now, setting) {
			return a.errorf("rule suggestion changed during confirmation; review it again")
		}
	}
	if *suggested {
		err = rulechoice.Reset(context.Background(), home, file, id, hash, setting)
	} else {
		err = rulechoice.Put(context.Background(), home, rulechoice.Choice{Source: file, Rule: id, TextHash: hash, Setting: setting})
	}
	if err != nil {
		return a.errorf("%v", declinedRecords(command, err))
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
