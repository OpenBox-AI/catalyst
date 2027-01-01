package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

// classifyingModel answers the way the on-device model classifies the rules
// these tests use: a pull-request rule is an action rule limited to its
// command, a planning rule is a workflow rule.
func classifyingModel(calls *int) func(*app, string) celcheck.Proposer {
	return func(*app, string) celcheck.Proposer {
		return func(_ context.Context, text string, _ []string, _ []celcheck.Feedback) (celcheck.Proposal, error) {
			*calls++
			p := celcheck.Proposal{CannotExpress: true, Explanation: "The on-device model judges each change against this rule.", Applicability: ruleclass.Unclear}
			switch {
			case strings.Contains(text, "pull request"):
				p.Applicability, p.Triggers = ruleclass.Action, []string{"gh pr create"}
			case strings.Contains(text, "definition of done"):
				p.Applicability = ruleclass.Workflow
			}
			return p, nil
		}
	}
}

const classRules = "version: 2\nrules:\n  - id: pr\n    text: Ask me before opening a pull request\n  - id: plan\n    text: Plan each change with a definition of done\n"

func classFixture(t *testing.T) (root, file string, calls *int) {
	t.Helper()
	root, calls = rulesFixture(t)
	rulesCompiler = classifyingModel(calls)
	file = filepath.Join(root, ".openbox", "constraints.yaml")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(classRules), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, file, calls
}

// storedClass reads a repository rule's class the way the hook does: keyed
// by the checkout's resolved rule file and the current prompt version.
func storedClass(t *testing.T, root, id string) (ruleclass.Entry, bool) {
	t.Helper()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	source, err := localcore.PreviewRepoRulePath(root)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := rulefile.Parse(mustRead(t, source))
	if err != nil {
		t.Fatal(err)
	}
	for _, fr := range rules {
		if fr.Label == id {
			return ruleclass.Lookup(home, ruleclass.Key{Source: filepath.Clean(source), Rule: ruleclass.RuleID(rulefile.ScopeRepo, id), Text: fr.Instruction, Version: lms.RuleCompilePromptVersion})
		}
	}
	t.Fatalf("no rule %s", id)
	return ruleclass.Entry{}, false
}

func compileAll(t *testing.T) string {
	t.Helper()
	a, out, errb := testApp(nil)
	if code := a.run([]string{"rules", "compile", "--all"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	return out.String()
}

func TestRulesCompileAllStoresEachRuleClassOnThisMachine(t *testing.T) {
	root, _, calls := classFixture(t)
	compileAll(t)
	if *calls != 2 {
		t.Fatalf("calls = %d", *calls)
	}
	if e, ok := storedClass(t, root, "pr"); !ok || e.Class != ruleclass.Action || len(e.Triggers) != 1 || e.Triggers[0] != "gh pr create" {
		t.Fatalf("pr = %+v %t", e, ok)
	}
	if e, ok := storedClass(t, root, "plan"); !ok || e.Class != ruleclass.Workflow || len(e.Triggers) != 0 {
		t.Fatalf("plan = %+v %t", e, ok)
	}
}

func TestRulesSetStoresTheRuleClassAfterItsLock(t *testing.T) {
	root, _ := rulesFixture(t)
	calls := new(int)
	rulesCompiler = classifyingModel(calls)
	v, code, errs := runRulesJSON(t, `{"text": "Plan each change with a definition of done"}`, "set", "--json")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if note, _ := v["note"].(string); strings.Contains(note, "class") {
		t.Fatalf("note = %q", note)
	}
	id, _ := v["id"].(string)
	if e, ok := storedClass(t, root, id); !ok || e.Class != ruleclass.Workflow {
		t.Fatalf("class = %+v %t", e, ok)
	}
	// A dry run stores nothing.
	if _, code, errs = runRulesJSON(t, `{"text": "Ask me before opening a pull request"}`, "set", "--json", "--dry-run"); code != exitOK {
		t.Fatalf("dry run: %d %s", code, errs)
	}
	home, _ := devconfig.Home()
	raw, _ := os.ReadFile(ruleclass.Path(home))
	if bytes.Count(raw, []byte(`"class"`)) != 1 {
		t.Fatalf("store after a dry run:\n%s", raw)
	}
}

// A new compile prompt version keeps a still-fresh lock entry: the rule is
// classified once, and neither the rule file nor its lock changes.
func TestRulesCompileAllClassifiesAFreshRuleOnceWithoutRewritingItsLock(t *testing.T) {
	root, file, calls := classFixture(t)
	rules, err := rulefile.Parse(mustRead(t, file))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	for _, fr := range rules {
		if err := lock.Put(fr, rulelock.Entry{Method: rulelock.MethodJudged, Check: map[string]any{"engine": "judge", "family": celcheck.JudgeFamily, "criterion": fr.Instruction}, Explanation: "Judged."}, "afm/test", "rule-compile-2"); err != nil {
			t.Fatal(err)
		}
	}
	lockPath := rulelock.PathFor(file)
	if err := rulelock.Write(lockPath, lock); err != nil {
		t.Fatal(err)
	}
	ruleBefore, lockBefore := mustRead(t, file), mustRead(t, lockPath)

	out := compileAll(t)
	if *calls != 2 {
		t.Fatalf("calls = %d, want one per rule\n%s", *calls, out)
	}
	if !bytes.Equal(mustRead(t, file), ruleBefore) || !bytes.Equal(mustRead(t, lockPath), lockBefore) {
		t.Fatalf("classification rewrote a repository file:\n%s\n%s", mustRead(t, file), mustRead(t, lockPath))
	}
	if e, ok := storedClass(t, root, "plan"); !ok || e.Class != ruleclass.Workflow {
		t.Fatalf("plan = %+v %t", e, ok)
	}

	*calls = 0
	compileAll(t)
	if *calls != 0 {
		t.Fatalf("a classified rule was compiled again (%d calls)", *calls)
	}
	// The extraction worker's background pass has nothing left to classify.
	a, _, _ := testApp(nil)
	if err := a.classifySourceRules(t.Context(), root, mustHome(t), compileSource{file: file}); err != nil || *calls != 0 {
		t.Fatalf("background pass: %v (%d calls)", err, *calls)
	}
}

func TestBackgroundClassificationClassifiesOnlyUnclassifiedFreshRules(t *testing.T) {
	root, file, calls := classFixture(t)
	compileAll(t)
	ruleBefore, lockBefore := mustRead(t, file), mustRead(t, rulelock.PathFor(file))
	home := mustHome(t)
	if err := os.Remove(ruleclass.Path(home)); err != nil {
		t.Fatal(err)
	}
	*calls = 0
	a, _, _ := testApp(nil)
	if err := a.classifySourceRules(t.Context(), root, home, compileSource{file: file}); err != nil {
		t.Fatal(err)
	}
	if *calls != 2 {
		t.Fatalf("calls = %d", *calls)
	}
	if e, ok := storedClass(t, root, "pr"); !ok || e.Class != ruleclass.Action {
		t.Fatalf("pr = %+v %t", e, ok)
	}
	if !bytes.Equal(mustRead(t, file), ruleBefore) || !bytes.Equal(mustRead(t, rulelock.PathFor(file)), lockBefore) {
		t.Fatal("background classification rewrote a repository file")
	}
}

// legacyLockEntry is the lock entry an engine without rule classes decodes,
// field for field; it rejects any key it does not know.
type legacyLockEntry struct {
	ID               string         `yaml:"id"`
	Key              string         `yaml:"key"`
	Model            string         `yaml:"model"`
	PromptVersion    string         `yaml:"prompt_version"`
	Method           string         `yaml:"method"`
	Check            map[string]any `yaml:"check"`
	Explanation      string         `yaml:"explanation"`
	CheckRevisionUID string         `yaml:"check_revision_uid"`
	CorrectedBy      *string        `yaml:"corrected_by"`
}

// Compiling a checkout leaves its rule and lock files in the format an older
// engine reads: no class key in either, and a strict decoder of the old lock
// entry accepts the lock.
func TestRuleClassesStayOutOfTheRuleAndLockFiles(t *testing.T) {
	_, file, _ := classFixture(t)
	compileAll(t)
	ruleRaw, lockRaw := mustRead(t, file), mustRead(t, rulelock.PathFor(file))
	for _, raw := range [][]byte{ruleRaw, lockRaw} {
		for _, key := range []string{"applicability", "command_triggers", "commandTriggers", "triggers", "class"} {
			if bytes.Contains(raw, []byte(key+":")) {
				t.Fatalf("%s written to a repository file:\n%s", key, raw)
			}
		}
	}
	if !bytes.Equal(ruleRaw, []byte(classRules)) {
		t.Fatalf("rule file changed:\n%s", ruleRaw)
	}
	if _, err := rulefile.Parse(ruleRaw); err != nil {
		t.Fatal(err)
	}
	if _, err := rulelock.Parse(lockRaw); err != nil {
		t.Fatal(err)
	}
	var legacy struct {
		Version int               `yaml:"version"`
		Entries []legacyLockEntry `yaml:"entries"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(lockRaw))
	dec.KnownFields(true)
	if err := dec.Decode(&legacy); err != nil || len(legacy.Entries) != 2 {
		t.Fatalf("an older engine rejects the lock: %v\n%s", err, lockRaw)
	}
	// Compiling again, with every rule fresh and classified, is a no-op on disk.
	compileAll(t)
	if !bytes.Equal(mustRead(t, file), ruleRaw) || !bytes.Equal(mustRead(t, rulelock.PathFor(file)), lockRaw) {
		t.Fatal("a second compile rewrote a repository file")
	}
}

func mustHome(t *testing.T) string {
	t.Helper()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	return home
}

func TestWorkflowSubjectFollowsConfiguredModel(t *testing.T) {
	root, file, calls := classFixture(t)
	selection := lms.BuiltinPair(lms.Codex)
	rulesCompiler = func(*app, string) celcheck.Proposer {
		return func(context.Context, string, []string, []celcheck.Feedback) (celcheck.Proposal, error) {
			*calls++
			if *calls == 1 {
				if err := lms.SaveInference(lms.InferenceConfig{Default: selection}); err != nil {
					t.Fatal(err)
				}
			}
			return celcheck.Proposal{CannotExpress: true, Applicability: ruleclass.Workflow, Subject: "ui"}, nil
		}
	}
	rulesLocalWrite(t, file, "version: 2\nrules:\n  - id: contrast\n    text: Check color contrast when styling screens\n")
	compileAll(t)
	if e, ok := storedClass(t, root, "contrast"); !ok || e.Model == selection.Identity() {
		t.Fatalf("classification attributed to a different model: %+v", e)
	}
	compileAll(t)
	compileAll(t)
	if e, ok := storedClass(t, root, "contrast"); !ok || e.Subject != "ui" || e.Model != selection.Identity() || *calls != 2 {
		t.Fatalf("after model change: %+v, calls=%d", e, *calls)
	}
}

// A mixed rule stored by an earlier version has its way of working classified
// once, and keeps its class and its probation clock. A rule that asks is
// left as it is.
func TestBackgroundClassificationReadsAMixedRuleOnce(t *testing.T) {
	root, file, calls := classFixture(t)
	const work = "Plan each change with a definition of done."
	rules := "version: 2\nrules:\n  - id: mixed\n    text: " + work + " Do not keep dead code.\n    on_violation: warn\n  - id: asks\n    text: " + work + " Do not keep old flags.\n    on_violation: acknowledge\n"
	if err := os.WriteFile(file, []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}
	compileAll(t)
	before, ok := storedClass(t, root, "mixed")
	if !ok || before.Class != ruleclass.Unclear || before.Work != "" {
		t.Fatalf("mixed = %+v %t", before, ok)
	}
	a, _, _ := testApp(nil)
	*calls = 0
	for range 2 {
		a.classifyCheckoutRules(log.New(io.Discard, "", 0), root)
	}
	after, _ := storedClass(t, root, "mixed")
	if *calls != 1 || after.Work != ruleclass.Workflow || after.Class != before.Class || !after.Updated.Equal(before.Updated) {
		t.Fatalf("calls %d, before %+v, after %+v", *calls, before, after)
	}
	if e, _ := storedClass(t, root, "asks"); e.Work != "" {
		t.Fatalf("asks = %+v", e)
	}
}
