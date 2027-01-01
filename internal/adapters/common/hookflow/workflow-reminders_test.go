package hookflow

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

const (
	planRule    = "Plan each change with a definition of done"
	summaryRule = "End each task with a short summary of what changed"
)

// reminderFixture is a checkout whose repository and personal rule files are
// compiled and classified the way `openbox rules compile` leaves them: two
// workflow rules (one personal), an action rule, a prohibition that was
// stored as workflow, and an exact rule stored as workflow.
type reminderFixture struct {
	perCallFixture
	home, repoFile, userFile string
}

const reminderRepoRules = `version: 2
rules:
  - id: plan
    text: ` + planRule + `
  - id: pr
    text: Ask me before opening a pull request
  - id: no-skip
    text: Never skip the tests before a commit
  - id: legacy
    text: Keep src/legacy frozen
`

func newReminderFixture(t *testing.T) reminderFixture {
	t.Helper()
	f := reminderFixture{perCallFixture: newPerCall(t)}
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	f.home = home
	f.repoFile = filepath.Join(f.root, filepath.FromSlash(localcore.RepoRuleFile))
	f.userFile = filepath.Join(home, localcore.UserRuleFile)
	f.writeRules(t, f.repoFile, reminderRepoRules, rulefile.Options{}, map[string]string{
		"plan": ruleclass.Workflow, "pr": ruleclass.Action, "no-skip": ruleclass.Workflow, "legacy": ruleclass.Workflow,
	})
	f.writeRules(t, f.userFile, "version: 2\nrules:\n  - id: summary\n    text: "+summaryRule+"\n", localcore.UserRuleOptions(home),
		map[string]string{"summary": ruleclass.Workflow})
	return f
}

// writeRules writes a rule file, a lock entry for each rule (legacy is exact,
// the rest judged) and each rule's class.
func (f reminderFixture) writeRules(t *testing.T, path, text string, opts rulefile.Options, classes map[string]string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	f.lock(t, path, opts)
	scope := rulefile.ScopeRepo
	if path == f.userFile {
		scope = rulefile.ScopeUser
	}
	rules, err := rulefile.ParseWith([]byte(text), opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, fr := range rules {
		class, ok := classes[fr.Label]
		if !ok {
			continue
		}
		key := ruleclass.Key{Source: filepath.Clean(path), Rule: ruleclass.RuleID(scope, fr.Label), Text: fr.Instruction, Version: lms.RuleCompilePromptVersion}
		if err := ruleclass.Put(t.Context(), f.home, key, ruleclass.Entry{Class: class}); err != nil {
			t.Fatal(err)
		}
	}
}

// lock compiles every rule of the file at path.
func (f reminderFixture) lock(t *testing.T, path string, opts rulefile.Options) {
	t.Helper()
	rules, err := rulefile.ParseWith(mustReadFile(t, path), opts)
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	for _, r := range rules {
		entry := rulelock.Entry{Method: rulelock.MethodJudged, Check: map[string]any{"engine": "judge", "family": "text-criterion", "criterion": r.Instruction}}
		if r.Label == "legacy" {
			entry = rulelock.Entry{Method: rulelock.MethodExact, Check: map[string]any{"engine": "cel", "input_version": 1, "expr": `changed("src/legacy/**")`}}
		}
		if err := lock.Put(r, entry, "m", "p"); err != nil {
			t.Fatal(err)
		}
	}
	if err := rulelock.Write(rulelock.PathFor(path), lock); err != nil {
		t.Fatal(err)
	}
}

// editRule rewrites one rule's words, compiles it again and classifies it.
func (f reminderFixture) editRule(t *testing.T, from, to, class string) {
	t.Helper()
	text := strings.Replace(string(mustReadFile(t, f.repoFile)), from, to, 1)
	if err := os.WriteFile(f.repoFile, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	f.lock(t, f.repoFile, rulefile.Options{})
	key := ruleclass.Key{Source: filepath.Clean(f.repoFile), Rule: ruleclass.RuleID(rulefile.ScopeRepo, "plan"), Text: to, Version: lms.RuleCompilePromptVersion}
	if err := ruleclass.Put(t.Context(), f.home, key, ruleclass.Entry{Class: class}); err != nil {
		t.Fatal(err)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func reminderLabels(rs []constraints.RuleReminder) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Label)
	}
	return out
}

// The reminders are exactly the rules Catalyst skips as workflow rules, and
// `openbox rules show --local` reports the class Catalyst applies.
func TestWorkflowRemindersAreTheRulesCatalystSkips(t *testing.T) {
	f := newReminderFixture(t)
	catalystJevAnswers(t, func(string) string { return "compliant" })
	reminders, err := workflowReminders(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	if got := reminderLabels(reminders); !slices.Equal(got, []string{"plan", "summary"}) {
		t.Fatalf("reminders = %v, want plan then the personal summary", got)
	}
	if reminders[0].Text != planRule || reminders[0].Personal || !reminders[1].Personal || reminders[1].Text != summaryRule {
		t.Fatalf("reminders = %+v", reminders)
	}

	load := CatalystRulesFor(nil, f.scope, f.root, "Bash", bashInput("git status"))
	_, rules, err := load()
	if err != nil {
		t.Fatal(err)
	}
	in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Bash", Input: bashInput("git status"), AutonomousRules: load}
	ev := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
	var skipped []string
	for _, r := range rules {
		if methodFor(ev, r.RuleUID) == "class" {
			skipped = append(skipped, r.Label)
		}
	}
	slices.Sort(skipped)
	if !slices.Equal(skipped, []string{"plan", "summary"}) {
		t.Fatalf("Catalyst skipped %v as workflow rules, the reminders are %v", skipped, reminderLabels(reminders))
	}

	want := map[string]string{"plan": "workflow", "summary": "workflow", "pr": "action", "no-skip": "unclear", "legacy": "workflow"}
	for _, r := range rules {
		file := f.repoFile
		if r.ScopeType == rulefile.ScopeUser {
			file = f.userFile
		}
		if got := LocalRuleClass(f.home, file, r); got != want[r.Label] {
			t.Errorf("class of %s = %q, want %q", r.Label, got, want[r.Label])
		}
		if got := LocalRuleClass(f.home, filepath.Join(t.TempDir(), "other.yaml"), r); got != RuleClassUnclassified {
			t.Errorf("class of %s read from another file = %q", r.Label, got)
		}
	}
}

func promptOnce(t *testing.T, scope constraints.Scope, prompt string) (string, bool) {
	t.Helper()
	var out bytes.Buffer
	wrote := PromptGoalHooks(log.New(&bytes.Buffer{}, "", 0), "UserPromptSubmit", GoalEvent{Scope: scope, Prompt: prompt}, &out)
	return out.String(), wrote
}

func agentContext(t *testing.T, line string) string {
	t.Helper()
	var doc struct {
		HookSpecificOutput struct {
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(line), &doc); err != nil {
		t.Fatalf("stdout is not one JSON line: %q", line)
	}
	return doc.HookSpecificOutput.AdditionalContext
}

func TestEveryPromptRemindersToldEachPrompt(t *testing.T) {
	f := newReminderFixture(t)
	captureSpawn(t)
	stubModelAvailable(t)
	read := timelineTrace(t)

	out, wrote := promptOnce(t, f.scope, "Add the export button")
	told := agentContext(t, out)
	if !wrote || !strings.Contains(told, "Workflow reminders from this repository") || !strings.Contains(told, planRule) ||
		!strings.Contains(told, summaryRule) || strings.Contains(told, "pull request") || strings.Contains(told, "skip the tests") {
		t.Fatalf("first prompt told %q", told)
	}
	st, err := constraints.Load(f.scope)
	if err != nil || st.RetoldRuleFingerprint == "" {
		t.Fatalf("fingerprint not recorded: %q %v", st.RetoldRuleFingerprint, err)
	}
	if out, _ := promptOnce(t, f.scope, "Now add a test"); !strings.Contains(agentContext(t, out), planRule) {
		t.Fatalf("unchanged prompt reminder missing: %q", out)
	}

	const edited = "Plan each change with a written definition of done"
	f.editRule(t, planRule, edited, ruleclass.Workflow)
	out, _ = promptOnce(t, f.scope, "Continue with the docs")
	if told := agentContext(t, out); !strings.Contains(told, edited) {
		t.Fatalf("an edited workflow rule was not re-told: %q", told)
	}
	if out, _ := promptOnce(t, f.scope, "And the changelog"); !strings.Contains(agentContext(t, out), edited) {
		t.Fatalf("updated prompt reminder missing: %q", out)
	}

	// Reworded into an action rule, it leaves the reminders: the rest are re-told.
	f.editRule(t, edited, "Ask me before deleting a migration", ruleclass.Action)
	out, _ = promptOnce(t, f.scope, "Next step")
	if told := agentContext(t, out); strings.Contains(told, "migration") || !strings.Contains(told, summaryRule) {
		t.Fatalf("after reclassifying, told %q", told)
	}

	var traced [][]string
	for _, r := range retoldRecords(read()) {
		if r.Summary != "hook=UserPromptSubmit" {
			t.Fatalf("re-tell summary = %q", r.Summary)
		}
		labels, _ := r.Detail["reminders"].([]any)
		var got []string
		for _, l := range labels {
			s, _ := l.(string)
			got = append(got, s)
		}
		if fp, _ := r.Detail["reminder_fingerprint"].(string); fp == "" {
			t.Fatalf("re-tell has no fingerprint: %+v", r.Detail)
		}
		if strings.Contains(strings.Join(got, " "), "definition") {
			t.Fatalf("the trace carries rule words: %v", got)
		}
		traced = append(traced, got)
	}
	want := [][]string{{"plan", "summary"}, {"plan", "summary"}, {"plan", "summary"}, {"plan", "summary"}, {"summary"}}
	if len(traced) != len(want) {
		t.Fatalf("traced re-tells = %v, want %v", traced, want)
	}
	for i := range want {
		if !slices.Equal(traced[i], want[i]) {
			t.Fatalf("traced re-tells = %v, want %v", traced, want)
		}
	}
}

// The first-change reminder comes with the prompt, and never with a lifecycle
// message, which would use it up before the work starts.
func TestOnlyThePromptGivesTheFirstChangeReminder(t *testing.T) {
	f := newReminderFixture(t)
	captureSpawn(t)
	stubModelAvailable(t)
	approvalsigtest.Confirmed(t, false)
	if err := rulechoice.Put(t.Context(), f.home, rulechoice.Choice{Source: f.repoFile, Rule: "repo:plan", TextHash: ruleclass.TextHash(planRule), Setting: rulechoice.Setting{Mode: "reminder", Moment: "first_change"}}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"Start", "Continue"} {
		out, _ := promptOnce(t, f.scope, p)
		s := agentContext(t, out)
		if !strings.Contains(s, planRule) || !strings.Contains(s, summaryRule) {
			t.Fatalf("wrong reminders: %s", s)
		}
	}
	logger := discard()
	for _, source := range []string{"startup", "resume", "compact"} {
		t.Run(source, func(t *testing.T) {
			var out bytes.Buffer
			LifecycleGoalHooks(logger, "SessionStart", GoalEvent{Scope: f.scope, Source: source}, time.Now(), &out)
			told := agentContext(t, out.String())
			if strings.Contains(told, planRule) || !strings.Contains(told, summaryRule) {
				t.Fatalf("wrong reminders: %s", told)
			}
		})
	}
	t.Run("subagent", func(t *testing.T) {
		var out bytes.Buffer
		SubagentGoalHooks(logger, "SubagentStart", GoalEvent{Scope: f.scope}, &out)
		told := agentContext(t, out.String())
		if strings.Contains(told, planRule) || !strings.Contains(told, summaryRule) {
			t.Fatalf("wrong reminders: %s", told)
		}
	})
}

// A re-tell that could not be written is owed again on the next prompt: the
// reminders are never dropped.
func TestWorkflowRemindersAreRetoldWhenTheWriteFails(t *testing.T) {
	f := newReminderFixture(t)
	captureSpawn(t)
	stubModelAvailable(t)
	if wrote := PromptGoalHooks(log.New(&bytes.Buffer{}, "", 0), "UserPromptSubmit", GoalEvent{Scope: f.scope, Prompt: "Start"}, failingWriter{}); wrote {
		t.Fatal("a failed write was reported as written")
	}
	if st, _ := constraints.Load(f.scope); st.RetoldRuleFingerprint != "" {
		t.Fatal("an undelivered re-tell was recorded as told")
	}
	if out, _ := promptOnce(t, f.scope, "Try again"); !strings.Contains(agentContext(t, out), planRule) {
		t.Fatalf("the reminders were not owed after a failed write: %q", out)
	}
}

// A re-tell the agent is owed after a compaction carries the reminders with
// the goal, and a subagent is told them too.
func TestOwedRetellAndSubagentCarryTheReminders(t *testing.T) {
	f := newReminderFixture(t)
	captureSpawn(t)
	stubModelAvailable(t)
	seedSubagentSession(t, f.scope)
	out, _ := promptOnce(t, f.scope, "keep going")
	told := agentContext(t, out)
	if !strings.Contains(told, subagentGoal) || !strings.Contains(told, planRule) || strings.Index(told, subagentGoal) > strings.Index(told, planRule) {
		t.Fatalf("owed re-tell = %q", told)
	}
	var sub bytes.Buffer
	if !SubagentGoalHooks(log.New(&bytes.Buffer{}, "", 0), "SubagentStart", GoalEvent{Scope: f.scope}, &sub) {
		t.Fatal("nothing told to the subagent")
	}
	if told := agentContext(t, sub.String()); !strings.Contains(told, subagentGoal) || !strings.Contains(told, summaryRule) {
		t.Fatalf("subagent told %q", told)
	}
}

// A compaction drops the reminders from the agent's context, whatever was
// recorded as told before it. Claude Code and Codex re-tell them with the
// goal at SessionStart(compact) and record that, so the next prompt does not
// repeat them; a SessionStart that answers too late leaves them owed to the
// next prompt. Muse takes no context after a compaction, so its next prompt
// re-tells the block with the reminders.
func TestWorkflowRemindersSurviveCompaction(t *testing.T) {
	f := newReminderFixture(t)
	captureSpawn(t)
	stubModelAvailable(t)
	logger := log.New(&bytes.Buffer{}, "", 0)
	for _, tc := range []struct {
		provider string
		late     bool
	}{{lms.Claude, false}, {lms.Codex, false}, {lms.Claude, true}, {lms.Muse, false}} {
		name := tc.provider
		if tc.late {
			name += "-late"
		}
		t.Run(name, func(t *testing.T) {
			scope, err := GoalScopeFor(tc.provider, "compact-"+name, f.root)
			if err != nil {
				t.Fatal(err)
			}
			if out, _ := promptOnce(t, scope, "Add the export button"); !strings.Contains(agentContext(t, out), planRule) {
				t.Fatalf("first prompt told %q", out)
			}
			if out, _ := promptOnce(t, scope, "Now add a test"); !strings.Contains(agentContext(t, out), planRule) {
				t.Fatalf("unchanged reminder missing: %q", out)
			}
			if tc.provider == lms.Muse {
				RetellOnNextPrompt(logger, scope)
			} else {
				start := time.Now()
				if tc.late {
					start = start.Add(-time.Hour)
				}
				var out bytes.Buffer
				LifecycleGoalHooks(logger, "SessionStart", GoalEvent{Scope: scope, Source: "compact"}, start, &out)
				if told := agentContext(t, out.String()); !strings.Contains(told, planRule) || !strings.Contains(told, summaryRule) {
					t.Fatalf("SessionStart(compact) told %q", told)
				}
			}
			out, _ := promptOnce(t, scope, "Continue")
			if !strings.Contains(agentContext(t, out), planRule) {
				t.Fatalf("prompt after compaction missed reminder: %q", out)
			}
			if out, _ := promptOnce(t, scope, "And the changelog"); !strings.Contains(agentContext(t, out), planRule) {
				t.Fatalf("next prompt missed reminder: %q", out)
			}
		})
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func stubModelAvailable(t *testing.T) {
	t.Helper()
	prev := modelKnownUnavailable
	modelKnownUnavailable = func(string) string { return "" }
	t.Cleanup(func() { modelKnownUnavailable = prev })
}

type incompleteContext struct{}

func (incompleteContext) Write(b []byte) (int, error) { return len(b) - 1, nil }

func TestEarlyReminderRequiresDelivery(t *testing.T) {
	f := newReminderFixture(t)
	captureSpawn(t)
	stubModelAvailable(t)
	approvalsigtest.Confirmed(t, false)
	if err := rulechoice.Put(t.Context(), f.home, rulechoice.Choice{Source: f.repoFile, Rule: "repo:plan", TextHash: ruleclass.TextHash(planRule), Setting: rulechoice.Setting{Mode: "reminder", Moment: "first_change"}}); err != nil {
		t.Fatal(err)
	}
	ev := GoalEvent{Scope: f.scope, Prompt: "Update the docs", PromptID: "turn1"}
	if PromptGoalHooks(discard(), "UserPromptSubmit", ev, incompleteContext{}) {
		t.Fatal("short write reported as complete")
	}
	check := func(want int) {
		t.Helper()
		st, err := constraints.Load(f.scope)
		if err != nil || len(st.Run.RemindersTold) != want {
			t.Fatalf("receipts %v err %v", st.Run.RemindersTold, err)
		}
	}
	check(0)
	var out bytes.Buffer
	ev.Activity.ContentPrivate = true
	PromptGoalHooks(discard(), "UserPromptSubmit", ev, &out)
	check(0)
	ev.Activity.ContentPrivate = false
	out.Reset()
	buf, warn, finish := WithSessionWarnings(&out, discard(), "UserPromptSubmit", f.scope.Provider, f.scope.SessionID, true, WarningOutputPolicy{MaxBytes: 180})
	warn("Review the proposed change")
	PromptGoalHooks(discard(), "UserPromptSubmit", ev, buf)
	finish()
	if out.Len() == 0 || strings.Contains(out.String(), planRule) {
		t.Fatalf("expected truncated context: %q", out.String())
	}
	check(0)
	out.Reset()
	if !PromptGoalHooks(discard(), "UserPromptSubmit", ev, &out) || !strings.Contains(agentContext(t, out.String()), planRule) {
		t.Fatalf("missing early context %s", out.String())
	}
	check(1)
	if earlyReceipt("turn1", "a") == earlyReceipt("turn2", "a") || earlyReceipt("turn1", "a") == earlyReceipt("turn1", "b") {
		t.Fatal("receipt lost turn or rule identity")
	}
}

func TestEarlyReminderLostContext(t *testing.T) {
	for _, source := range []string{"compact", "resume", "deferred"} {
		t.Run(source, func(t *testing.T) {
			f := newReminderFixture(t)
			captureSpawn(t)
			stubModelAvailable(t)
			approvalsigtest.Confirmed(t, false)
			if err := rulechoice.Put(t.Context(), f.home, rulechoice.Choice{Source: f.repoFile, Rule: "repo:plan", TextHash: ruleclass.TextHash(planRule), Setting: rulechoice.Setting{Mode: "reminder", Moment: "first_change"}}); err != nil {
				t.Fatal(err)
			}
			ev := GoalEvent{Scope: f.scope, Prompt: "Update the guide", PromptID: "turn1"}
			var out bytes.Buffer
			PromptGoalHooks(discard(), "UserPromptSubmit", ev, &out)
			state, err := constraints.Load(f.scope)
			if err != nil || len(state.Run.RemindersTold) != 1 {
				t.Fatalf("missing delivery %v %v", state.Run.RemindersTold, err)
			}
			if source == "deferred" {
				RetellOnNextPrompt(discard(), f.scope)
			} else {
				LifecycleGoalHooks(discard(), "SessionStart", GoalEvent{Scope: f.scope, Source: source}, time.Now(), &out)
			}
			recordEarlyGuidance(&out, discard(), ev, state.Run.StartedAt, []constraints.RuleReminder{{Ref: "late", Moment: "first_change"}}, "late")
			after, err := constraints.Load(f.scope)
			if err != nil || len(after.Run.RemindersTold) != 0 {
				t.Fatalf("context loss left a prompt receipt %v %v", after.Run.RemindersTold, err)
			}
		})
	}
}

// Measure prompt processing and the receipt write. Model extraction is
// queued but never run.
func TestEarlyReminderTiming(t *testing.T) {
	if os.Getenv("OPENBOX_TEST_REMINDER_TIME") != "1" {
		t.Skip("opt-in prompt timing")
	}
	f := newReminderFixture(t)
	captureSpawn(t)
	stubModelAvailable(t)
	approvalsigtest.Confirmed(t, false)
	if err := rulechoice.Put(t.Context(), f.home, rulechoice.Choice{Source: f.repoFile, Rule: "repo:plan", TextHash: ruleclass.TextHash(planRule), Setting: rulechoice.Setting{Mode: "reminder", Moment: "first_change"}}); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{lms.Claude, lms.Codex, lms.Muse} {
		var elapsed []time.Duration
		for i := range 102 {
			scope, err := GoalScopeFor(provider, "measure-"+strconv.Itoa(i), f.root)
			if err != nil {
				t.Fatal(err)
			}
			ev := GoalEvent{Scope: scope, Prompt: "Update the guide", PromptID: "turn"}
			var out bytes.Buffer
			start := time.Now()
			PromptGoalHooks(discard(), "UserPromptSubmit", ev, &out)
			took := time.Since(start)
			if !strings.Contains(agentContext(t, out.String()), planRule) {
				t.Fatalf("%s is missing the early reminder", provider)
			}
			if i >= 2 {
				elapsed = append(elapsed, took)
			}
		}
		slices.Sort(elapsed)
		t.Logf("%s 100 prompts, p95 %v", provider, elapsed[94])
	}
}

// The agent is told a mixed rule in full, once and with no second duty,
// while Catalyst still checks what the rule forbids.
func TestMixedRuleIsToldAndStillChecked(t *testing.T) {
	f := newReminderFixture(t)
	f.writeRules(t, f.repoFile, "version: 2\nrules:\n  - id: scout\n    text: "+mixedRule+"\n    on_violation: warn\n", rulefile.Options{},
		map[string]string{"scout": ruleclass.Unclear})
	key := ruleclass.Key{Source: filepath.Clean(f.repoFile), Rule: ruleclass.RuleID(rulefile.ScopeRepo, "scout"), Text: mixedRule, Version: lms.RuleCompilePromptVersion}
	if err := ruleclass.Put(t.Context(), f.home, key, ruleclass.Entry{Class: ruleclass.Unclear, Work: ruleclass.Workflow}); err != nil {
		t.Fatal(err)
	}
	visited := 0
	reminders, err := loadWorkflowReminders(f.scope, func(r constraints.ActiveRule, _ string, _ catalystClass) string {
		if r.Label == "scout" {
			visited++
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(reminders, func(r constraints.RuleReminder) bool { return r.Label == "scout" })
	if i < 0 || reminders[i].Text != mixedRule || reminders[i].Moment != "every_prompt" || visited != 0 {
		t.Fatalf("reminders %+v, duties %d", reminders, visited)
	}
}
