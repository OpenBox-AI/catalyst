package hookflow

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// remindedAlready records that the agent was already reminded of a goal flag
// under the session's current goal, so the next flag is a repeat. Call it
// after the goal is set.
func remindedAlready(t *testing.T, scope constraints.Scope) {
	t.Helper()
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		constraints.RemindDrift(s, constraints.DriftResult{Signals: []constraints.DriftSignal{{Kind: constraints.SignalGoalJudge}}}, "", "", time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// goalJudgeRepeatSession is a block-mode goal session whose agent was
// already reminded of one flag: the next flag asks the developer.
func goalJudgeRepeatSession(t *testing.T, sid string) (string, constraints.Scope) {
	t.Helper()
	root, scope := goalJudgeSession(t, sid)
	remindedAlready(t, scope)
	return root, scope
}

func shellInput(command string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"command": command})
	return b
}

// The first goal flag in block mode goes to the agent, never to the
// developer: with the next call on an agent that can be told something, and
// by holding that call once on one that cannot (Muse). The reminder names
// the change, the goal, why, and what to do.
func TestGoalFlagRemindsTheAgentFirstOnEveryAgent(t *testing.T) {
	for _, a := range goalJudgeAgents {
		t.Run(a.name, func(t *testing.T) {
			root, scope := goalJudgeSession(t, "goal-first-"+a.name)
			if stopped, out, note := goalJudgeCall(t, a, scope, root, "login/index.ts", "change flow", "first"); stopped || out != "" || note != "" {
				t.Fatalf("the change was stopped or told something before it was judged: stopped=%v out=%q note=%q", stopped, out, note)
			}
			stopped, out, note := goalJudgeCall(t, a, scope, root, "login/form.ts", "another change", "second")
			told := note
			if a.held {
				if !stopped {
					t.Fatalf("the call was not held once: %q", out)
				}
				told = out
			} else if stopped {
				t.Fatalf("the first flag stopped the call: %s", out)
			}
			if asksTheDeveloper(out) {
				t.Fatalf("the first flag asked the developer: %s", out)
			}
			for _, want := range []string{"login/index.ts", "Fix the login page", "Why: the model gave no reason", "If it is needed, say why; otherwise undo it."} {
				if !strings.Contains(told, want) {
					t.Fatalf("the reminder lacks %q: %s", want, told)
				}
			}
			s, _ := constraints.Load(scope)
			if s.Interruptions.Total != 0 || len(constraints.PendingDriftQuestions(s)) != 0 || len(s.Asks.Records) != 0 {
				t.Fatalf("the developer was interrupted: %+v", s.Interruptions)
			}
			if !constraints.DriftReminded(s, constraints.DriftResult{Signals: []constraints.DriftSignal{{Kind: constraints.SignalGoalJudge}}}) {
				t.Fatal("the reminder was not recorded")
			}
		})
	}
}

// A held call is held once: the same call made again goes on, and its own
// verdict is not mistaken for a repeat of the one just told.
func TestGoalFlagHoldOnceThenTheRetryGoesOn(t *testing.T) {
	muse := goalJudgeAgents[3]
	root, scope := goalJudgeSession(t, "goal-held-retry")
	goalJudgeCall(t, muse, scope, root, "login/index.ts", "change flow", "first")
	if stopped, _, _ := goalJudgeCall(t, muse, scope, root, "login/form.ts", "another change", "second"); !stopped {
		t.Fatal("the call was not held")
	}
	if stopped, out, _ := goalJudgeCall(t, muse, scope, root, "login/form.ts", "another change", "second"); stopped {
		t.Fatalf("the retry was held again: %s", out)
	}
}

// The same flag again asks the developer, on every agent: the agent was
// reminded once, and the question says so.
func TestGoalFlagRepeatAsksTheDeveloperOnEveryAgent(t *testing.T) {
	for _, a := range goalJudgeAgents {
		t.Run(a.name, func(t *testing.T) {
			root, scope := goalJudgeSession(t, "goal-repeat-"+a.name)
			goalJudgeCall(t, a, scope, root, "login/index.ts", "change flow", "first")
			// The second call carries the reminder (Muse: held, then goes on).
			goalJudgeCall(t, a, scope, root, "login/form.ts", "another change", "second")
			if a.held {
				goalJudgeCall(t, a, scope, root, "login/form.ts", "another change", "second")
			}
			stopped, out, _ := goalJudgeCall(t, a, scope, root, "login/view.ts", "a third change", "third")
			if !stopped || !asksTheDeveloper(out) {
				t.Fatalf("the repeat did not ask: stopped=%v %s", stopped, out)
			}
			for _, want := range []string{"login/form.ts", "Assessment:"} {
				if !strings.Contains(out, want) {
					t.Fatalf("the question lacks %q: %s", want, out)
				}
			}
		})
	}
}

// A flag followed by an irreversible step asks the developer instead of
// reminding the agent, on every agent: the step cannot be taken back.
func TestGoalFlagThenIrreversibleStepAsksTheDeveloper(t *testing.T) {
	for _, a := range goalJudgeAgents {
		t.Run(a.name, func(t *testing.T) {
			root, scope := goalJudgeSession(t, "goal-irreversible-"+a.name)
			goalJudgeCall(t, a, scope, root, "login/index.ts", "change flow", "first")
			stopped, out, _ := goalCall(t, a, scope, root, "Bash", shellInput("git push --force origin main"), "push")
			if !stopped || !asksTheDeveloper(out) {
				t.Fatalf("an irreversible step after a flag did not ask: stopped=%v %s", stopped, out)
			}
			if !strings.Contains(out, "cannot be undone") || !strings.Contains(out, "login/index.ts") {
				t.Fatalf("the question does not say why it asks: %s", out)
			}
		})
	}
}

// A flag followed by a reversible shell step is a reminder, not a question.
func TestGoalFlagThenOrdinaryShellStepReminds(t *testing.T) {
	codex := goalJudgeAgents[2]
	root, scope := goalJudgeSession(t, "goal-ordinary-shell")
	goalJudgeCall(t, codex, scope, root, "login/index.ts", "change flow", "first")
	stopped, out, note := goalCall(t, codex, scope, root, "Bash", shellInput("go build ./..."), "build")
	if stopped || out != "" || !strings.Contains(note, "undo it") {
		t.Fatalf("an ordinary step was stopped or not reminded: stopped=%v out=%q note=%q", stopped, out, note)
	}
}

// stagedVerdict puts a finished goal verdict for an earlier call in the
// session, waiting to be delivered with the next call.
func stagedVerdict(t *testing.T, scope constraints.Scope, id, trigger, result string) {
	t.Helper()
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		s.PostJudgements = append(s.PostJudgements, constraints.PostJudgement{ID: id, Fingerprint: id, Tool: "Write", Trigger: trigger,
			Request: constraints.BatchRequest{Goal: "Fix the login page", Changing: true}, GoalRevision: s.EffectiveGoal().Revision,
			Status: constraints.PostJudgeDone, Verdicts: constraints.BatchVerdicts{Goal: &constraints.ItemVerdict{ID: constraints.GoalItemID, Result: result, Reason: "the model's reason"}},
			At: time.Now().UTC()})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// While a goal reminder is open, an irreversible step asks the developer
// even when no new verdict comes with it: the agent was told and has not
// shown it is back on the goal.
func TestOpenGoalReminderMakesAnIrreversibleStepAsk(t *testing.T) {
	for _, a := range goalJudgeAgents {
		t.Run(a.name, func(t *testing.T) {
			root, scope := goalJudgeRepeatSession(t, "goal-open-"+a.name)
			if s, _ := constraints.Load(scope); !constraints.GoalReminderOpen(s) {
				t.Fatal("the reminder is not open")
			}
			stopped, out, _ := goalCall(t, a, scope, root, "Bash", shellInput("git push --force origin main"), "push")
			if !stopped || !asksTheDeveloper(out) {
				t.Fatalf("an irreversible step under an open reminder did not ask: stopped=%v %s", stopped, out)
			}
			for _, want := range []string{"cannot be undone", "reminded of an earlier change"} {
				if !strings.Contains(out, want) {
					t.Fatalf("the question lacks %q: %s", want, out)
				}
			}
			// A reversible step under the same reminder is not asked.
			if stopped, out, _ := goalCall(t, a, scope, root, "Bash", shellInput("go build ./..."), "build"); stopped {
				t.Fatalf("a reversible step was stopped: %s", out)
			}
		})
	}
}

// A goal check that passed a call, delivered after the reminder, closes it:
// the next irreversible step is not asked on its account.
func TestAPassedGoalCheckClosesTheReminder(t *testing.T) {
	codex := goalJudgeAgents[2]
	root, scope := goalJudgeRepeatSession(t, "goal-closed")
	stagedVerdict(t, scope, "ok", "login/index.ts", constraints.TextOK)
	if stopped, out, _ := goalCall(t, codex, scope, root, "Bash", shellInput("go vet ./..."), "vet"); stopped {
		t.Fatalf("a reversible step was stopped: %s", out)
	}
	if s, _ := constraints.Load(scope); constraints.GoalReminderOpen(s) {
		t.Fatal("the delivered PASS did not close the reminder")
	}
	if stopped, out, _ := goalCall(t, codex, scope, root, "Bash", shellInput("git push --force origin main"), "push"); stopped && strings.Contains(out, "reminded of an earlier change") {
		t.Fatalf("a closed reminder still asked: %s", out)
	}
}

// Two flags delivered with one call are a reminder for the first and a
// question for the second: the developer is asked once, and the call is held.
func TestTwoFlagsOnOneCallRemindThenAsk(t *testing.T) {
	for _, a := range goalJudgeAgents {
		t.Run(a.name, func(t *testing.T) {
			root, scope := goalJudgeSession(t, "goal-two-"+a.name)
			stagedVerdict(t, scope, "one", "login/index.ts", constraints.TextBreaks)
			stagedVerdict(t, scope, "two", "login/form.ts", constraints.TextBreaks)
			stopped, out, _ := goalJudgeCall(t, a, scope, root, "login/view.ts", "third", "third")
			if !stopped || !asksTheDeveloper(out) {
				t.Fatalf("two flags on one call did not ask: stopped=%v %s", stopped, out)
			}
			s, _ := constraints.Load(scope)
			if got := len(constraints.PendingDriftQuestions(s)); got != 1 {
				t.Fatalf("%d questions were opened, want 1", got)
			}
		})
	}
}

// Muse names its shell tool "bash": an irreversible step under an open
// reminder asks there as it does under "Bash" on the other agents.
func TestOpenGoalReminderMakesAMuseShellStepAsk(t *testing.T) {
	muse := goalJudgeAgents[3]
	root, scope := goalJudgeRepeatSession(t, "goal-open-muse-bash")
	stopped, out, _ := goalCall(t, muse, scope, root, "bash", shellInput("git push --force origin main"), "push")
	if !stopped || !asksTheDeveloper(out) || !strings.Contains(out, "cannot be undone") {
		t.Fatalf("a Muse irreversible step under an open reminder did not ask: stopped=%v %s", stopped, out)
	}
}
