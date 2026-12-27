package hookflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
// the developer, whatever "Let my agent decide" says. Saved rules, organization
// policy, self-protection, the security scan and the goal keep their own
// results: when one of them also holds the action, nothing here changes.

// criticalEffect is the proven effect that only the developer may allow, or
// nil. An action that OpenBox does not recognize, such as a build tool or a
// script, has none. A hard reset and a forced clean always have one, also when
// nothing is unsaved: the developer decides each time.
func criticalEffect(ctx context.Context, in PerCallInput, ev CatalystActionEvaluation, security RuntimeATRDecision) *alwaysAskItem {
	if item := shownEffect(ctx, in, ev, security); item != nil {
		return item
	}
	home, _ := os.UserHomeDir()
	if safety.DiscardsWork(in.Tool, in.Input, in.Cwd, home) {
		return cannotBeUndone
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
// hold. reading marks a prompt whose goal and rules are still being read: an
// action with a critical effect then waits for them, and nobody is asked.
func (e *CatalystActionEvaluation) settleChatRules(ctx context.Context, in PerCallInput, state constraints.State, security RuntimeATRDecision, reading bool) {
	denied, held := 0, 0
	for _, c := range e.Checks {
		if c.Verdict == catalystDeny {
			denied++
			if chatRuleHold(c) {
				held++
			}
		}
	}
	if e.NonOverridable || security.NonOverridable || denied != held || held == 0 && !reading {
		return
	}
	if item := criticalEffect(ctx, in, *e, security); item != nil {
		if held > 0 {
			e.critical = item
			return
		}
		e.waits, e.NonOverridable = true, true
		e.add(constraints.SourceSession, "", "extraction", catalystDeny, "The latest prompt is still being read, and the action "+item.effect+", so it waits for that prompt's goal and rules.")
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
