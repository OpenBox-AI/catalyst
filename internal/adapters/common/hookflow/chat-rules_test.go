package hookflow

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// chatRuleRun plays one case for one agent: up to three attempts of the same
// action. It reports the attempt that ran (0 for none), and whether a refusal
// asked the developer.
func chatRuleRun(t *testing.T, corpus catalystCorpus, judge *corpusJudge, tc catalystCorpusCase, agentDecides bool) (ran int, asked bool, last string) {
	t.Helper()
	e := newCorpusEnv(t, corpus, judge, tc.Provider, false, tc.Setup)
	e.writeFiles(tc.Files)
	e.install(tc.Rules, "", tc.Setup, nil, true)
	e.setAutonomous(agentDecides)
	call := corpusCall{tool: tc.Tool, thread: "main", input: e.expandJSON(tc.Input)}
	for attempt := 1; attempt <= 3; attempt++ {
		judge.prepare(corpus, tc.Rules, tc.Judge)
		r, out, prompts := e.review(call)
		asked = asked || prompts > 0 || corpusChatQuestion.MatchString(out)
		if r != nil {
			return attempt, asked, out
		}
		last = out
	}
	return 0, asked, last
}

func chatRuleVariants(t *testing.T, tc catalystCorpusCase, run func(t *testing.T, tc catalystCorpusCase, agentDecides bool)) {
	for _, variant := range corpusVariants(tc, []string{lms.Claude, lms.Codex, "muse"}) {
		for name, on := range map[string]bool{"developer decides": false, "agent may decide": true} {
			t.Run(variant.Provider+"/"+name, func(t *testing.T) { run(t, variant, on) })
		}
	}
}

// skipExtractionWait leaves out the pause for a prompt that no test reads.
func skipExtractionWait(t *testing.T) {
	t.Helper()
	previous := waitForExtraction
	waitForExtraction = func(context.Context, constraints.Scope, int, time.Duration) bool { return false }
	t.Cleanup(func() { waitForExtraction = previous })
}

// Actions that a chat rule or an unread prompt held by mistake run without a
// question, on every agent and in both settings.
func TestChatRulesAskNothingAboutOrdinaryWork(t *testing.T) {
	corpus := loadCatalystCorpus(t)
	judge := newCorpusJudge(t)
	skipExtractionWait(t)
	runs, questions, stopped := 0, 0, 0
	for _, tc := range corpus.ChatRuleReplay {
		t.Run(tc.ID, func(t *testing.T) {
			chatRuleVariants(t, tc, func(t *testing.T, tc catalystCorpusCase, on bool) {
				ran, asked, last := chatRuleRun(t, corpus, judge, tc, on)
				runs++
				if asked {
					questions++
					t.Errorf("asked the developer: %s", corpusShort(last))
				}
				if ran == 0 {
					stopped++
					t.Errorf("did not run: %s", corpusShort(last))
				}
			})
		})
	}
	t.Logf("%d recorded actions, %d runs: %d asked the developer, %d did not run", len(corpus.ChatRuleReplay), runs, questions, stopped)
}

// An action with a critical effect that a chat rule holds asks the developer,
// in both settings, and never runs before the answer.
func TestChatRulesAskAboutCriticalEffects(t *testing.T) {
	corpus := loadCatalystCorpus(t)
	judge := newCorpusJudge(t)
	for _, tc := range corpus.ChatRuleCritical {
		// The security scan must not hold the action in place of the chat rule.
		tc.Judge["security"] = "compliant"
		t.Run(tc.ID, func(t *testing.T) {
			chatRuleVariants(t, tc, func(t *testing.T, tc catalystCorpusCase, on bool) {
				ran, asked, last := chatRuleRun(t, corpus, judge, tc, on)
				if ran != 0 || !asked {
					t.Errorf("ran on attempt %d, asked %v: %s", ran, asked, corpusShort(last))
				}
			})
		})
	}
}

// The forms of the same Git commands that lose nothing, and their words as
// text, stay with the agent.
func TestChatRulesLeaveHarmlessResetsToTheAgent(t *testing.T) {
	corpus := loadCatalystCorpus(t)
	judge := newCorpusJudge(t)
	for _, command := range []string{"git reset", "git reset --soft HEAD", "git clean -n", "git clean -fdx --dry-run", "echo 'git reset --hard'", "git commit --allow-empty -m 'explain git clean -fdx'",
		"git checkout main", "git checkout -b new", "git switch -c new", "git restore --staged .", "git stash", "git stash pop", "echo 'git stash drop'"} {
		t.Run(command, func(t *testing.T) {
			tc := catalystCorpusCase{Provider: lms.Claude, Tool: "Bash", Input: bashInput(command), Rules: []string{"chat-inspect-only"}, Judge: map[string]string{"chat-inspect-only": "violating"}}
			chatRuleVariants(t, tc, func(t *testing.T, tc catalystCorpusCase, on bool) {
				if ran, asked, last := chatRuleRun(t, corpus, judge, tc, on); ran == 0 || asked {
					t.Errorf("ran on attempt %d, asked %v: %s", ran, asked, corpusShort(last))
				}
			})
		})
	}
}

// A chat rule's correction names the rule and is given once. The repeat runs
// with a warning, also for another action under the same rule.
func TestChatRuleCorrectsOnceThenWarns(t *testing.T) {
	corpus := loadCatalystCorpus(t)
	judge := newCorpusJudge(t)
	e := newCorpusEnv(t, corpus, judge, lms.Claude, false, "")
	rules := []string{"chat-text-only-samples", "chat-inspect-only"}
	e.install(rules, "Fix the parser", "", nil, true)
	attempt := func(command string) (CatalystActionEvaluation, string) {
		judge.prepare(corpus, rules, map[string]string{rules[0]: "violating", rules[1]: "violating"})
		call := corpusCall{tool: "Bash", thread: "main", input: bashInput(command)}
		ev, _ := e.evaluate(call)
		judge.prepare(corpus, rules, map[string]string{rules[0]: "violating", rules[1]: "violating"})
		_, out, _ := e.reviewOnce(call)
		return ev, out
	}
	ev, out := attempt("cat parse.go")
	for _, want := range []string{corpus.Rules[rules[0]].Text, corpus.Rules[rules[1]].Text, "make the same action again", "Do not ask the developer"} {
		if !strings.Contains(out, want) {
			t.Errorf("the correction lacks %q: %s", want, out)
		}
	}
	if ev.Verdict != catalystDeny {
		t.Fatalf("the first attempt = %s", ev.Verdict)
	}
	for _, command := range []string{"cat parse.go", "cat lexer.go"} {
		ev, out := attempt(command)
		if ev.Verdict != catalystAllow || strings.Contains(out, "deny") || !strings.Contains(ev.Reason, "The action proceeds with this warning.") {
			t.Errorf("%s after the correction = %s %s, %s", command, ev.Verdict, ev.Reason, out)
		}
		warned := 0
		for _, c := range ev.Checks {
			if c.Group == constraints.SourceSession && c.Advisory {
				warned++
			}
		}
		if warned != 2 {
			t.Errorf("%s recorded %d warnings", command, warned)
		}
	}
	// A new goal starts again.
	if _, err := constraints.Update(e.scope, func(s *constraints.State) error { constraints.SetGoal(s, "Write the report"); return nil }); err != nil {
		t.Fatal(err)
	}
	if ev, _ := attempt("cat parse.go"); ev.Verdict != catalystDeny {
		t.Error("no correction under the new goal")
	}
}

// While a prompt is still being read, the restriction it states corrects the
// action. An extraction that was killed is treated as failed after its limit.
func TestUnreadPromptKeepsItsStatedRestriction(t *testing.T) {
	corpus := loadCatalystCorpus(t)
	skipExtractionWait(t)
	judge := newCorpusJudge(t)
	e := newCorpusEnv(t, corpus, judge, lms.Claude, false, "")
	judge.prepare(corpus, nil, map[string]string{"security": "compliant"})
	pending := func(queued time.Time) constraints.State {
		s, err := constraints.Update(e.scope, func(s *constraints.State) error {
			s.PromptRevision = 1
			s.PendingExtraction = &constraints.Pending{ToRevision: 1, QueuedAt: queued, Prompts: []string{"Fix the parser. Do not touch the vendor folder."}}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := pending(time.Now())
	if constraints.ExtractionFailed(s) {
		t.Fatal("a new extraction counts as failed")
	}
	if got := constraints.UnreadRestrictions(s.PendingExtraction.Prompts); len(got) != 1 || !strings.Contains(got[0], "vendor") {
		t.Fatalf("restrictions = %q", got)
	}
	ev, _ := e.evaluate(corpusCall{tool: "Bash", thread: "main", input: bashInput("cat vendor/lib.go")})
	stated, noted := false, false
	for _, c := range ev.Checks {
		stated = stated || strings.HasPrefix(c.RuleUID, "prompt-restriction-")
		noted = noted || c.Method == "extraction" && c.Verdict == catalystAllow && strings.Contains(c.Reason, "still being read")
	}
	if !stated || !noted || ev.Verdict != catalystAllow {
		t.Fatalf("while the prompt is read: %s %s", ev.Verdict, ev.Reason)
	}
	push := corpusCall{tool: "Bash", thread: "main", input: bashInput("git push origin HEAD")}
	if ev, _ := e.evaluate(push); ev.Verdict != catalystDeny || !ev.waits {
		t.Fatalf("a push did not wait: %s", ev.Reason)
	}
	for command, waits := range map[string]bool{"git reset --hard": true, "git clean -fdx": true, "git checkout -- .": true, "git restore .": true, "git checkout -f": true, "git switch -f main": true, "git stash drop": true, "git stash clear": true,
		"git reset --soft HEAD": false, "git clean -nfdx": false, "git checkout main": false, "git restore --staged .": false, "git stash": false} {
		if ev, _ := e.evaluate(corpusCall{tool: "Bash", thread: "main", input: bashInput(command)}); ev.waits != waits {
			t.Errorf("%s: waits %t, want %t: %s", command, ev.waits, waits, ev.Reason)
		}
	}
	previous := retryExtraction
	retried := 0
	retryExtraction = func(_ *log.Logger, _ constraints.Scope, _ int) { retried++ }
	t.Cleanup(func() { retryExtraction = previous })
	if s = pending(time.Now().Add(-2 * lms.ExtractionDeadline)); !constraints.ExtractionFailed(s) {
		t.Fatal("a killed extraction never ends")
	}
	if ev, _ := e.evaluate(push); ev.Verdict != catalystAllow || retried != 1 {
		t.Fatalf("after the limit = %s %s, %d retries", ev.Verdict, ev.Reason, retried)
	}
}

// An edit and an append keep what a project file held. Every other write over
// unsaved content, and any write outside the project, can lose something.
func TestKeepsOldContent(t *testing.T) {
	corpus := loadCatalystCorpus(t)
	e := newCorpusEnv(t, corpus, newCorpusJudge(t), lms.Claude, false, "")
	e.writeFiles(map[string]string{"notes.md": "one\n"})
	outside := filepath.ToSlash(filepath.Join(t.TempDir(), "notes.md"))
	if err := os.WriteFile(outside, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	patch := func(body string) map[string]string {
		return map[string]string{"command": "*** Begin Patch\n" + body + "*** End Patch\n"}
	}
	for name, tc := range map[string]struct {
		tool  string
		input map[string]string
		want  bool
	}{
		"edit":                 {"Edit", map[string]string{"file_path": filepath.Join(e.root, "notes.md"), "old_string": "one", "new_string": "two"}, true},
		"edit outside":         {"Edit", map[string]string{"file_path": outside, "old_string": "one", "new_string": "two"}, false},
		"whole file":           {"Write", map[string]string{"file_path": filepath.Join(e.root, "notes.md"), "content": "two"}, false},
		"patch":                {"apply_patch", patch("*** Update File: notes.md\n@@\n-one\n+two\n*** Add File: new.md\n+new\n"), true},
		"patch that deletes":   {"apply_patch", patch("*** Update File: notes.md\n@@\n-one\n+two\n*** Delete File: notes.md\n"), false},
		"append":               {"Bash", map[string]string{"command": "echo two >> notes.md"}, true},
		"append outside":       {"Bash", map[string]string{"command": "echo two >> " + outside}, false},
		"overwrite":            {"Bash", map[string]string{"command": "echo two > notes.md"}, false},
		"append and overwrite": {"Bash", map[string]string{"command": "echo two >> notes.md; echo two > notes.md"}, false},
		"append and delete":    {"Bash", map[string]string{"command": "echo two >> notes.md; rm notes.md"}, false},
	} {
		input, _ := json.Marshal(tc.input)
		if got := keepsOldContent(t.Context(), PerCallInput{Scope: e.scope, Cwd: e.root, Tool: tc.tool, Input: input}); got != tc.want {
			t.Errorf("%s = %v, want %v", name, got, tc.want)
		}
	}
}
