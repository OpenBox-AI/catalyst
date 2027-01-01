package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

// A rule's applicability class (action, workflow or unclear) is kept on this
// machine in the OpenBox home (internal/localcore/ruleclass), never in the
// rule or lock file, whose strict format older engines read. It is written
// after the rule's lock entry, keyed by the rule file, the rule, its text and
// the compile prompt version, so a new prompt version classifies a rule again
// without rewriting a lock entry that is still fresh.

// lmsClassifyBudget bounds the background classification a session's
// extraction worker runs for the rules of its checkout.
const lmsClassifyBudget = 2 * time.Minute

// ruleFileScope is the scope of a rule file: the personal file in the OpenBox
// home, or else a repository's.
func ruleFileScope(home, file string) string {
	if filepath.Clean(file) == filepath.Clean(filepath.Join(home, localcore.UserRuleFile)) {
		return rulefile.ScopeUser
	}
	return rulefile.ScopeRepo
}

// ruleClassKey is the store key of rule fr of ruleFile under the current
// compile prompt version.
func ruleClassKey(ruleFile, scope string, fr rulefile.FileRule) ruleclass.Key {
	return ruleclass.Key{Source: filepath.Clean(ruleFile), Rule: ruleclass.RuleID(scope, fr.Label), Text: fr.Instruction, Version: lms.RuleCompilePromptVersion}
}

// storeRuleClass records the class a compile returned for fr once its lock
// entry is written. A compile with no class (a check the caller supplied)
// stores nothing; the rule is classified later.
func storeRuleClass(ctx context.Context, home, ruleFile, scope string, fr rulefile.FileRule, out celcheck.Outcome) error {
	if out.Applicability == "" {
		return nil
	}
	return ruleclass.Put(ctx, home, ruleClassKey(ruleFile, scope, fr), ruleclass.Entry{Model: out.ClassifierModel, Class: out.Applicability, Subject: out.Subject, Triggers: out.Triggers})
}

// classifyFreshRule classifies a compiled rule whose lock entry is still
// fresh but which has no class for the current prompt version: one compile,
// of which only the class is kept. The lock entry is left as it is.
// classified is false when the rule needed nothing.
func (a *app) classifyFreshRule(ctx context.Context, root, home string, source compileSource, fr rulefile.FileRule, lock rulelock.File) (classified bool, err error) {
	if fr.Format != 2 || !rulefile.Checked(fr.Status) {
		return false, nil
	}
	if _, fresh := lock.Lookup(fr); !fresh {
		return false, nil
	}
	scope := ruleFileScope(home, source.file)
	if entry, ok := ruleclass.Lookup(home, ruleClassKey(source.file, scope, fr)); ok && entry.Model == lms.ResolveDefault(ctx).Identity() {
		return a.classifyMixedRule(ctx, root, home, source, scope, fr, entry)
	}
	out, err := compileRuleContext(ctx, a, root, compileRequest{Text: fr.Instruction, Scope: &ruleScope{Paths: fr.Trigger.Paths}})
	if err != nil {
		return false, err
	}
	if out.Applicability == "" {
		return false, errors.New("the compile returned no applicability class")
	}
	if err := storeRuleClass(ctx, home, source.file, scope, fr, out); err != nil {
		return false, err
	}
	return true, nil
}

// classifyMixedRule classifies, once, the part of a mixed rule that describes
// a way of working. When that part is a workflow, Catalyst reminds the agent
// of the rule and checks only what it forbids. The rule keeps its class and
// the time it was classified, which starts its probation clock.
func (a *app) classifyMixedRule(ctx context.Context, root, home string, source compileSource, scope string, fr rulefile.FileRule, entry ruleclass.Entry) (classified bool, err error) {
	if entry.Work != "" || !hookflow.SplitsMixedRules(fr.OnViolation) {
		return false, nil
	}
	work, _, ok := constraints.SplitMixedRule(fr.Instruction)
	if !ok {
		return false, nil
	}
	out, err := compileRuleContext(ctx, a, root, compileRequest{Text: work, Scope: &ruleScope{Paths: fr.Trigger.Paths}})
	if err != nil {
		return false, err
	}
	if out.Applicability == "" {
		return false, errors.New("the compile returned no applicability class")
	}
	entry.Work = out.Applicability
	return true, ruleclass.Put(ctx, home, ruleClassKey(source.file, scope, fr), entry)
}

// classifyCheckoutRules classifies, in the background of a session's
// extraction worker, the compiled repository and personal rules of checkout
// that have no class yet. It never writes a rule or lock file, and stops at
// the first rule the model cannot classify.
func (a *app) classifyCheckoutRules(logger *log.Logger, checkout string) {
	home, err := devconfig.Home()
	if err != nil {
		logger.Printf("rule classification: %v", err)
		return
	}
	ctx, cancel := context.WithTimeout(lms.WithBackgroundClassification(context.Background()), lmsClassifyBudget)
	defer cancel()
	sources := []compileSource{{file: filepath.Join(home, localcore.UserRuleFile), opts: localcore.UserRuleOptions(home)}}
	if checkout != "" {
		repoFile, err := localcore.PreviewRepoRulePath(checkout)
		if err != nil {
			logger.Printf("rule classification: %v", err)
		} else {
			sources = append([]compileSource{{file: repoFile}}, sources...)
		}
	}
	for _, source := range sources {
		if err := a.classifySourceRules(ctx, checkout, home, source); err != nil {
			logger.Printf("rule classification of %s: %v", source.file, err)
			return
		}
	}
}

func (a *app) classifySourceRules(ctx context.Context, root, home string, source compileSource) error {
	raw, err := os.ReadFile(source.file)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	rules, err := rulefile.ParseWith(raw, source.opts)
	if err != nil {
		return err
	}
	lock, err := rulelock.Read(rulelock.PathFor(source.file))
	if err != nil {
		return err
	}
	for _, fr := range rules {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := a.classifyFreshRule(ctx, root, home, source, fr, lock); err != nil {
			return fmt.Errorf("rule %s: %w", fr.Label, err)
		}
	}
	return nil
}
