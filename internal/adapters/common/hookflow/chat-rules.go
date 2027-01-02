package hookflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// A rule taken from the chat advises the agent. The first action that breaks
// it is refused with a correction, once for each rule and goal, and a repeat
// runs with a recorded warning. A chat rule that could not be checked never
// refuses the action. Only an action with a critical effect is still held for
// the developer, whatever "Let my agent decide" says. It is held when a chat
// rule is broken, and also when a chat rule names that effect in its own
// words, whatever the judge says of it. A local check that verifies a conflict
// with an explicit restriction also says whether the effect is critical. A
// harmless one is the agent's to settle, like any other. Saved rules, organization
// policy, self-protection, the security scan and the goal keep their own
// results: when one of them also holds the action, nothing here changes.

// unreadRulePrefix starts the name of a restriction that a prompt states before
// its goal and rules were read.
const unreadRulePrefix = "prompt-restriction-"

// criticalEffect is the proven effect that only the developer may allow, or
// nil. An action that OpenBox does not recognize, such as a build tool, has
// none, apart from a script that is read to publish (scriptedPublishing). A hard reset and a forced clean always have one, also when
// nothing is unsaved: the developer decides each time.
func criticalEffect(ctx context.Context, in PerCallInput, ev CatalystActionEvaluation, security RuntimeATRDecision) *alwaysAskItem {
	// criticalStep already checks for discarded work in each PowerShell call.
	if item := shownEffect(ctx, in, ev, security); item != nil || check.KindOf(in.Tool) == check.KindPowerShell {
		return item
	}
	home, _ := os.UserHomeDir()
	if safety.DiscardsWork(in.Tool, in.Input, in.Cwd, home) {
		return cannotBeUndone
	}
	if item := trappedEffect(ctx, in, home); item != nil {
		return item
	}
	if len(scriptedPublishing(in)) > 0 {
		return publishes
	}
	return nil
}

// trappedEffect is the critical effect of a command that a trap runs later, if
// any. The readers of effects take a trap for a harmless call.
func trappedEffect(ctx context.Context, in PerCallInput, home string) *alwaysAskItem {
	command, ok := shellcmd.FromToolInput(in.Input)
	if !ok || check.KindOf(in.Tool) != check.KindShell {
		return nil
	}
	for _, c := range shellcmd.Parse(command, in.Cwd, home).Calls {
		handler, _ := trapHandler(c)
		if handler == "" {
			continue
		}
		later := in
		later.Input, _ = json.Marshal(map[string]string{"command": handler})
		if item := cmp.Or(namedLoss(ctx, later), criticalStep(ctx, later)); item != nil {
			return item
		}
		if safety.DiscardsWork(later.Tool, later.Input, later.Cwd, home) {
			return cannotBeUndone
		}
	}
	return nil
}

// shownEffect is the critical effect that the readers of effects name, if any.
func shownEffect(ctx context.Context, in PerCallInput, ev CatalystActionEvaluation, security RuntimeATRDecision) *alwaysAskItem {
	switch item := alwaysAskFor(ctx, in, ev, security); item {
	case mayNotBeUndone:
		return criticalStep(ctx, in)
	case losesContent:
		if keepsOldContent(ctx, in) {
			return nil
		}
		return cannotBeUndone
	case unverified:
		// The proof reader failed. The other reader can still name an effect.
		if item := namedLoss(ctx, in); item != nil {
			return item
		}
		return criticalStep(ctx, in)
	default:
		return item
	}
}

// namedLoss is the critical effect that the reader of losses names, if any.
func namedLoss(ctx context.Context, in PerCallInput) *alwaysAskItem {
	reason, bad, known := heldCannotBeUndone(ctx, in)
	switch {
	case bad && safety.Publishes(reason):
		return publishes
	case bad && known && (reason != overwritesUnsaved || !keepsOldContent(ctx, in)):
		return cannotBeUndone
	}
	return nil
}

// criticalStep reads each step of a longer command alone. The reader names one
// reason for the whole command, so an earlier step whose effect is only
// possible could stand before a push or a deletion.
func criticalStep(ctx context.Context, in PerCallInput) *alwaysAskItem {
	if check.KindOf(in.Tool) == check.KindPowerShell {
		if items, _ := powerShellCritical(in); len(items) > 0 {
			return items[0]
		}
		return nil
	}
	command, ok := shellcmd.FromToolInput(in.Input)
	if !ok || check.KindOf(in.Tool) != check.KindShell {
		return nil
	}
	home, _ := os.UserHomeDir()
	for _, step := range shellSteps(command, in.Cwd, home) {
		alone := in
		alone.Input, _ = json.Marshal(map[string]string{"command": step})
		if item := namedLoss(ctx, alone); item != nil {
			return item
		}
	}
	return nil
}

// keepsOldContent reports an action whose writes over unsaved content in the
// project lose nothing: an edit call carries the text that it replaces, and
// an append only adds text. Each other write must be to a new or saved file.
func keepsOldContent(ctx context.Context, in PerCallInput) bool {
	kept := func(path string) bool { return previousContentKept(ctx, in.Scope.Checkout, in.Cwd, path) }
	project := func(path string) bool {
		return insideCheckout(constraints.Canonical(in.Scope.Checkout), constraints.Canonical(absoluteIn(in.Cwd, path)))
	}
	home, _ := os.UserHomeDir()
	text, shell := safety.TypedShellText(in.Tool, in.Input)
	if !shell {
		text, shell = shellcmd.FromToolInput(in.Input)
		shell = shell && check.KindOf(in.Tool) == check.KindShell
	}
	if !shell {
		changes := classifyCall(in.Scope, in.Cwd, in.Tool, in.Input).Changes
		return len(changes) > 0 && !slices.ContainsFunc(changes, func(c constraints.FileChange) bool {
			return c.Op != check.OpRead && !(c.Op == constraints.OpEdit && project(c.Path)) && !(c.Op == check.OpWrite && kept(c.Path))
		})
	}
	appended := map[string]int{}
	for _, call := range shellcmd.Parse(text, in.Cwd, home).Calls {
		for _, r := range call.Redirects {
			if r.Literal && !r.Glob && (r.Op == ">>" || r.Op == "&>>") {
				appended[absoluteIn(call.Cwd, r.Target)]++
			}
		}
	}
	_, _, local := safety.IrreversibilityHeld(in.Tool, in.Input, in.Cwd, home)
	for _, c := range local.Changes {
		if path := absoluteIn(in.Cwd, c.Path); c.Op == check.OpWrite && appended[path] > 0 && project(path) {
			appended[path]--
		} else if c.Op != check.OpRead && c.Op != check.OpRename && !kept(c.Path) {
			return false
		}
	}
	return true
}

func absoluteIn(dir, path string) string {
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return filepath.Clean(path)
}

// chatRuleHold reports a denial by a rule taken from the chat.
func chatRuleHold(c CatalystActionCheck) bool {
	return c.Group == constraints.SourceSession && c.RuleUID != "" && c.Verdict == catalystDeny && !c.final
}

func chatRuleKey(in PerCallInput, agent string, c CatalystActionCheck) string {
	return correctionKey(correlationID(in.Activity.Correlation.ThreadID), agent, correctable{source: "rule", rule: c.RuleUID})
}

// settleChatRules applies the table above to an action that only chat rules
// hold. reading marks a prompt whose goal and rules are still being read. An
// action with a critical effect then waits for them, and so does one that a
// local check found to break an earlier rule, because that prompt can lift the
// rule. Nobody is asked.
func (e *CatalystActionEvaluation) settleChatRules(ctx context.Context, in PerCallInput, state constraints.State, security RuntimeATRDecision, reading bool) {
	if e.NonOverridable || security.NonOverridable {
		return
	}
	denied, held, liftable := 0, 0, false
	var proven *alwaysAskItem
	for _, c := range e.Checks {
		if c.Verdict == catalystDeny {
			denied++
			if chatRuleHold(c) {
				held++
				if c.verifiedEffect {
					proven = cmp.Or(proven, c.proven)
					liftable = liftable || !strings.HasPrefix(c.RuleUID, unreadRulePrefix)
				}
			}
		}
	}
	if denied != held {
		// A prior correction is not permission for a proven critical
		// effect, even if another check also holds the action.
		if proven != nil {
			e.critical = cmp.Or(criticalEffect(ctx, in, *e, security), proven)
		}
		return
	}
	named := e.chatRulesThatNameEffects()
	if held == 0 && !reading && len(named) == 0 {
		return
	}
	item := cmp.Or(criticalEffect(ctx, in, *e, security), proven)
	if reading && (item != nil || liftable) {
		// The latest prompt can ask for exactly this action, or lift the rule
		// that holds it, so neither a question nor a correction is due yet.
		why := "the action breaks an earlier rule that this prompt can change"
		if item != nil {
			why = "the action " + item.effect
		}
		e.waits, e.NonOverridable = true, true
		e.add(constraints.SourceSession, "", "extraction", catalystDeny, "The latest prompt is still being read, and "+why+", so it waits for that prompt's goal and rules.")
		return
	}
	if item != nil {
		if held > 0 {
			e.critical = item
		}
		if len(named) > 0 {
			items, acts := criticalEffects(ctx, in, item)
			if effect := e.holdNamedEffect(state, named, items, acts, e.critical); effect != nil {
				e.critical = effect
			}
		}
		return
	}
	identity, _ := ctx.Value(toolIdentity{}).(toolIdentity)
	// A session that keeps only rule decisions counts no corrections.
	corrected := func(c CatalystActionCheck) bool {
		return c.unevaluated || in.Scope.RuleDecisionsOnly || constraints.CorrectionOffered(state, chatRuleKey(in, identity.agent, c))
	}
	if slices.ContainsFunc(e.Checks, func(c CatalystActionCheck) bool { return chatRuleHold(c) && !corrected(c) }) {
		e.corrects = true
		return
	}
	for i := range e.Checks {
		if c := &e.Checks[i]; chatRuleHold(*c) {
			c.Verdict, c.Advisory = catalystAllow, true
			c.Reason += " The action proceeds with this warning."
		}
	}
}

// chatRulesThatNameEffects reads the critical effects that the chat rules of
// this action name in their own words, by the index of the rule's check. An
// exact check decided its rule without the judge, so its answer stands.
func (e *CatalystActionEvaluation) chatRulesThatNameEffects() map[int]map[string]namedEffect {
	var out map[int]map[string]namedEffect
	for i, c := range e.Checks {
		if c.Group != constraints.SourceSession || c.RuleUID == "" || c.probation || c.final || !slices.Contains([]string{"jev", "class"}, c.Method) {
			continue
		}
		if effects := namedEffects(e.ruleText[c.Group+"\x00"+c.RuleUID]); len(effects) > 0 {
			if out == nil {
				out = map[int]map[string]namedEffect{}
			}
			out[i] = effects
		}
	}
	return out
}

// criticalEffects are first and every other critical effect of the action.
// The readers name one effect for a whole command, so "rm notes.md && git push"
// could hide the one that a rule names. Each step is therefore read alone.
// acts are the ways in which the steps publish.
func criticalEffects(ctx context.Context, in PerCallInput, first *alwaysAskItem) (items []*alwaysAskItem, acts []string) {
	items = []*alwaysAskItem{first}
	add := func(item *alwaysAskItem) {
		if item != nil && !slices.ContainsFunc(items, func(known *alwaysAskItem) bool { return known.label == item.label }) {
			items = append(items, item)
		}
	}
	if check.KindOf(in.Tool) == check.KindPowerShell {
		more, acts := powerShellCritical(in)
		for _, item := range more {
			add(item)
		}
		return items, acts
	}
	add(namedLoss(ctx, in))
	command, ok := shellcmd.FromToolInput(in.Input)
	if !ok || check.KindOf(in.Tool) != check.KindShell {
		return items, []string{otherAct}
	}
	home, _ := os.UserHomeDir()
	// A call inside a word of another call is read before that call.
	owner := func(script string) (c shellcmd.Call) {
		if calls := shellcmd.Parse(script, in.Cwd, home).Calls; len(calls) > 0 {
			c = calls[len(calls)-1]
		}
		return c
	}
	calls := shellcmd.Parse(command, in.Cwd, home).Calls
	steps := shellSteps(command, in.Cwd, home)
	if changesGit(command, calls) {
		acts = append(acts, forcePushAct)
	}
	for _, c := range calls {
		if act := callPublishAct(c); act != "" {
			acts = append(acts, act)
		}
		switch handler, known := trapHandler(c); {
		case !known:
			acts = append(acts, forcePushAct)
		case handler != "":
			steps = append(steps, handler)
			for _, later := range shellcmd.Parse(handler, in.Cwd, home).Calls {
				if act := callPublishAct(later); act != "" {
					acts = append(acts, act)
				}
			}
		}
	}
	scripted := scriptedPublishing(in)
	if acts = append(acts, scripted...); len(scripted) > 0 {
		add(publishes)
	}
	// The steps leave out a call that is the whole command.
	last := owner(command)
	if len(last.Substitutions) > 0 && callPublishAct(last) == "" || len(steps) > heldStepsMax {
		acts = append(acts, unreadPublishAct(last))
	}
	for _, step := range steps[:min(len(steps), heldStepsMax)] {
		alone := in
		alone.Input, _ = json.Marshal(map[string]string{"command": step})
		effect, loss := criticalEffect(ctx, alone, CatalystActionEvaluation{}, RuntimeATRDecision{}), namedLoss(ctx, alone)
		add(effect)
		add(loss)
		call := owner(step)
		// The command of a trap is a step of its own.
		handler, _ := trapHandler(call)
		if (effect == publishes || loss == publishes) && handler == "" && callPublishAct(call) == "" && len(scriptedPublishing(alone)) == 0 {
			acts = append(acts, unreadPublishAct(call))
		}
	}
	if len(acts) == 0 {
		acts = append(acts, unreadPublishAct(last))
	}
	return items, acts
}

// holdNamedEffect holds a critical action when a chat rule names one of its
// effects, and returns that effect, or nil. Without a condition in the rule
// the judge's answer changes nothing. With one, a decided "compliant" lets
// the action run, and so does a class that leaves the action out. A rule that
// names another way to publish than the action's counts as one with a
// condition: "Do not merge" can allow a push. Once one rule holds the action,
// every rule that names an effect of it does, so the developer's answer covers
// the retry whatever the judge says then. held is the effect when a chat rule
// already holds the action, also one that a local check decided.
func (e *CatalystActionEvaluation) holdNamedEffect(state constraints.State, named map[int]map[string]namedEffect, items []*alwaysAskItem, acts []string, held *alwaysAskItem) *alwaysAskItem {
	names := map[int]*alwaysAskItem{}
	for _, item := range items {
		for i, effects := range named {
			c := e.Checks[i]
			if effects[item.label] == effectNotNamed {
				continue
			}
			if names[i] == nil {
				names[i] = item
			}
			compliant := c.Verdict == catalystAllow && !c.Advisory && !c.Fallback && !c.Skipped
			outright := effects[item.label] == effectNamed &&
				(item != publishes || slices.ContainsFunc(acts, func(act string) bool { return ruleNamesAct(effects, act) }))
			if held == nil && (outright || !compliant) {
				held = item
			}
		}
	}
	if held == nil {
		return nil
	}
	for i, item := range names {
		c := &e.Checks[i]
		c.namesEffect = true
		if c.Verdict == catalystDeny {
			continue // the judge's own finding says more
		}
		label := c.RuleUID
		for _, rule := range state.AllConstraints() {
			if rule.UID == c.RuleUID {
				label = rule.ID
			}
		}
		c.Verdict = catalystDeny
		c.Advisory, c.Fallback, c.Skipped, c.quiet, c.privateReason = false, false, false, false, ""
		c.Reason = ruleReason(constraints.ActiveRule{Label: label}, e.denialDetail("The action "+item.effect+", and this rule names that effect.", e.ruleText[c.Group+"\x00"+c.RuleUID], ""))
	}
	return held
}

// chatRuleRepeat follows the correction for a chat rule. The check can be
// mistaken, so the agent learns what to do then without asking anyone.
const chatRuleRepeat = " If the rule does not cover this action, make the same action again: it then runs, and the session timeline records a warning. Do not ask the developer about it."

// correctChatRules counts the correction for every chat rule that holds the
// action, so that no repeat is refused for one of them again, and returns it.
func (e CatalystActionEvaluation) correctChatRules(ctx context.Context, in PerCallInput, agent string, security RuntimeATRDecision) guidance {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	_, _ = constraints.UpdateCtx(ctx, in.Scope, func(s *constraints.State) error {
		if s.Recovery != nil {
			return errors.New("session state unavailable")
		}
		for _, c := range e.Checks {
			if chatRuleHold(c) {
				constraints.OfferCorrection(s, chatRuleKey(in, agent, c))
			}
		}
		return nil
	})
	c, _ := correctionFor(e.correctables(security))
	if c == nil {
		return guidance{}
	}
	goal, rule := "", ""
	if e.describe {
		goal, rule = e.goal, e.deniedRule()
	}
	return guidance{lead: c.render(goal, rule), source: c.source, stop: c.stop}
}
